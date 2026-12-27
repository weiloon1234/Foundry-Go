// Package orm declares typed tables and runs their queries and writes.
// Applications annotate models with //foundry:model, and the generated code
// calls DefineGenerated. For example: orders := DefineGenerated("orders", func(b Builder[Order], o *Order) OrderTable { ... }).
package orm

import (
	"database/sql/driver"

	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"reflect"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/modelmeta"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
)

// Builder binds fields during Define. Example: TextOf(b, &o.Email).
type Builder[M any] struct{ state *declaration }

type declaration struct {
	core          *tableCore
	template      unsafe.Pointer
	typ           reflect.Type
	fields        map[int]*columnCore
	errors        []error
	sealed        bool
	noTimestamps  bool
	noSoftDeletes bool
	tableBound    bool
	methods       methodInspection
}

// methodInspection holds the checks that enumerate a type's methods by reflection.
// The linker keeps every exported method of every type in a program that can reach
// one of them, so only Define references them.
type methodInspection struct {
	model func(*declaration) bool
	table func(d *declaration, schema, table reflect.Type)
}

type tableCore struct {
	typ           reflect.Type
	slots         map[int]*slotCore
	model         querycore.ModelDefinition
	columns       []*columnCore
	primary       *columnCore
	selections    []querycore.SelectItem
	err           error
	check         func() error
	mutators      []querycore.FieldMutator
	hooks         func() hookSet
	observers     func(lifecycle.Observers) ([]func() hookSet, error)
	observed      func(lifecycle.Observers, querycore.MutationKind) bool
	retrieval     func() retrievalSet
	readFactories func(lifecycle.Observers) ([]func() retrievalSet, error)
	readObserved  func(lifecycle.Observers) bool
}

type columnCore struct {
	owner              *tableCore
	field              reflect.StructField
	metadata           querycore.Column
	operand            querycore.ValueExpression
	offset             uintptr
	scan               func(unsafe.Pointer) any
	get                func(unsafe.Pointer) (driver.Value, error)
	automatic          func(any) (querycore.AssignmentValue, error)
	storedAssignment   func(any) (querycore.AssignmentValue, error)
	kind               codec.ParameterType
	collatable         bool
	role               string
	uuid               bool
	open               func(database.Row, func() (driver.Value, error), unsafe.Pointer) error
	sensitive          bool
	check              func() error
	stored             reflect.Type
	bindMutator        func(any) error
	bindNamedMutator   func(any) error
	mutator            querycore.FieldMutator
	explicitMutator    bool
	requiresMutator    bool
	primaryMapping     bool
	snapshot           func(unsafe.Pointer, unsafe.Pointer)
	equal              func(unsafe.Pointer, unsafe.Pointer) bool
	nullablePolicy     any
	nullableProjection any
}

// Option configures a declaration. Example: Define("logs", declare, NoTimestamps()).
type Option struct {
	noTimestamps, noSoftDeletes bool
	fingerprint                 string
	hooks                       func() hookSet
	hookModel                   reflect.Type
	retrieval                   func() retrievalSet
	retrievalModel              reflect.Type
	scopeModel                  reflect.Type
	scopeTable                  reflect.Type
	scopes                      func(any, *tableCore) []querycore.ScopeDefinition
}

// NoTimestamps disables CreatedAt/UpdatedAt conventions. Example: NoTimestamps().
func NoTimestamps() Option { return Option{noTimestamps: true} }

// Define binds and seals one table, collecting errors for Check. It finds the model's
// Mutate methods by reflection, which makes the program's binary larger than
// DefineGenerated does. Example: Define("orders", declare).
func Define[M any, T CheckedTable](name string, declare func(Builder[M], *M) T, opts ...Option) T {
	return define(name, declare, opts, methodInspection{model: bindModelMethods, table: checkShadowedMethods})
}

// DefineGenerated is Define for the code that foundry generate writes. Generation has
// checked the model's Mutate and Access methods and the names of the table's fields, and
// the code passes each Mutate method to its column, so nothing is looked up here.
// Example: DefineGenerated("orders", declare, ModelFingerprint("<generated SHA-256>")).
func DefineGenerated[M any, T CheckedTable](name string, declare func(Builder[M], *M) T, opts ...Option) T {
	return define(name, declare, opts, methodInspection{})
}

func define[M any, T CheckedTable](name string, declare func(Builder[M], *M) T, opts []Option, methods methodInspection) (result T) {
	template := new(M)
	d := &declaration{core: &tableCore{typ: reflect.TypeFor[M](), slots: make(map[int]*slotCore), model: querycore.ModelDefinition{Table: name}}, template: unsafe.Pointer(template), typ: reflect.TypeFor[M](), fields: make(map[int]*columnCore), methods: methods}
	d.core.observers = lifecycle.ObserverFactories[M, hookSet]
	d.core.observed = observed[M]
	d.core.readFactories = lifecycle.RetrievalObserverFactories[M, retrievalSet]
	d.core.readObserved = lifecycle.HasRetrievalObservers[M]
	var scopeSource func(any, *tableCore) []querycore.ScopeDefinition
	for _, opt := range opts {
		if opt.fingerprint != "" {
			fields := []modelmeta.FieldTag{}
			if d.typ.Kind() == reflect.Struct {
				for i := 0; i < d.typ.NumField(); i++ {
					f := d.typ.Field(i)
					fields = append(fields, modelmeta.FieldTag{Name: f.Name, Tag: string(f.Tag)})
				}
			}
			if modelmeta.Fingerprint(fields) != opt.fingerprint {
				d.fail("model", "model changed since generation; run foundry generate")
			}
		}

		if opt.retrievalModel != nil {
			if opt.retrievalModel != d.typ || opt.retrieval == nil || d.core.retrieval != nil {
				d.fail("retrieval", "declare one retrieval factory for this model")
			}
			d.core.retrieval = opt.retrieval
		}
		if opt.scopeModel != nil {
			if opt.scopeModel != d.typ || opt.scopeTable != reflect.TypeFor[T]() || opt.scopes == nil || d.core.model.ScopeSource != nil {
				d.fail("scopes", "declare one lazy scope source for this model")
			}
			d.core.model.ScopeSource = &querycore.LazyScopes{}
			scopeSource = opt.scopes
		}
		d.noTimestamps = d.noTimestamps || opt.noTimestamps
		d.noSoftDeletes = d.noSoftDeletes || opt.noSoftDeletes
		if opt.hookModel != nil {
			if opt.hookModel != d.typ {
				d.fail("hooks", "hook factory belongs to a different model")
			}
			if d.core.hooks != nil {
				d.fail("hooks", "declare one per-write hook factory")
			}
			d.core.hooks = opt.hooks
			if opt.hooks == nil {
				d.fail("hooks", "hook factory is missing")
			}
		}

	}
	if d.typ.Kind() != reflect.Struct {
		d.errors = append(d.errors, safeerror.New(fmt.Sprintf("orm %s: model must be a struct", name)))
	}
	if declare == nil {
		d.errors = append(d.errors, safeerror.New(fmt.Sprintf("orm %s: declaration callback is missing", name)))
	} else {
		result = declare(Builder[M]{d}, template)
	}
	attachDeclaration(d, reflect.ValueOf(&result).Elem())
	seal(d)
	if scopeSource != nil {
		snapshot := result
		d.core.model.ScopeSource.Source = func() []querycore.ScopeDefinition { return scopeSource(snapshot, d.core) }
	}
	return result
}

// CheckedTable is implemented by embedded tables. Example: Check(Orders, Users).
type CheckedTable interface{ ormError() error }

// Check reports every declaration error. Example: if err := Check(Orders); err != nil { return err }.
func Check(tables ...CheckedTable) error {
	var errs []error
	for _, t := range tables {
		if ormcore.NilDescriptor(t) {
			errs = append(errs, safeerror.New("orm: missing table"))
		} else {
			errs = append(errs, callback.Isolated("validate ORM declaration", func() error { return t.ormError() }))
		}
	}
	return safeerror.Join("operation failed", errs...)
}

func (d *declaration) fail(field, message string) {
	d.errors = append(d.errors, safeerror.New(fmt.Sprintf("orm %s.%s: %s", d.core.model.Table, field, message)))
}

func bindField(d *declaration, ptr unsafe.Pointer, typ reflect.Type, nullable bool, kind codec.ParameterType) *columnCore {
	c := &columnCore{}
	if d == nil {
		return c
	}
	if d.sealed {
		c.owner = &tableCore{err: safeerror.New("orm: declarations are sealed; declare fields inside Define")}
		return c
	}
	c.owner = d.core
	index, err := modelmeta.FieldAt(d.typ, d.template, ptr, typ)
	if err != nil {
		d.fail("?", err.Error())
		return c
	}
	f := d.typ.Field(index)
	if _, exists := d.fields[index]; exists {
		d.fail(f.Name, "field is already declared; TableOf is the only key binding; use NumberKey(tbl.Key()) or TextKey(tbl.Key()) for capabilities")
		return c
	}
	if typ.PkgPath() == "github.com/weiloon1234/Foundry-Go/database/relation" {
		d.fail(f.Name, "relation slots cannot be declared as persisted columns")
		return c
	}
	c.field = f
	c.offset = f.Offset
	c.kind = kind
	c.uuid = typ.PkgPath() == "github.com/weiloon1234/Foundry-Go/model" && strings.HasPrefix(typ.Name(), "ID[")
	c.metadata = querycore.Column{Name: modelmeta.Snake(f.Name), Nullable: nullable}
	parseTag(d, c)
	c.operand = querycore.FieldRef{Table: d.core.model.Table, Column: c.metadata.Name}
	d.fields[index] = c
	return c
}

// ModelFingerprint binds generated declarations to the model's ordered fields and tags.
// Example: ModelFingerprint("<generated SHA-256>").
func ModelFingerprint(fingerprint string) Option { return Option{fingerprint: fingerprint} }

func parseTag(d *declaration, c *columnCore) {
	tag, err := modelmeta.ParseModelTag(string(c.field.Tag))
	if err != nil {
		d.fail(c.field.Name, err.Error())
		return
	}
	if tag.Ignore {
		d.fail(c.field.Name, "transient field cannot be declared as a column")
		return
	}
	if tag.Column != "" {
		c.metadata.Name = tag.Column
	}
	c.metadata.DatabaseDefault = tag.DatabaseDefault
}

func seal(d *declaration) {
	d.sealed = true
	if d.typ.Kind() == reflect.Struct {
		for i := 0; i < d.typ.NumField(); i++ {
			f := d.typ.Field(i)
			if _, err := modelmeta.ParseModelTag(string(f.Tag)); err != nil {
				d.fail(f.Name, err.Error())
			}
			if d.core.slots[i] != nil {
				if _, persisted := d.fields[i]; persisted {
					d.fail(f.Name, "a field cannot be both a persisted column and an extension slot")
				}
				continue
			}
			if _, ok := d.fields[i]; !ok {
				tags, err := modelmeta.ParseModelTag(string(f.Tag))
				if err != nil {
					d.fail(f.Name, err.Error())
					continue
				}
				if tags.Ignore {
					continue
				}
				if !f.IsExported() || f.Anonymous {
					d.fail(f.Name, "persisted fields must be exported, non-embedded; use foundry:\"-\" to skip")
					continue
				}
				if f.Type.PkgPath() == "github.com/weiloon1234/Foundry-Go/database/relation" {
					if tags.StorageTag() != "" {
						d.fail(f.Name, "relation slots cannot have persistence tags")
					}
					continue
				}
				d.fail(f.Name, "persisted field is undeclared; bind it or tag foundry:\"-\"")
			}
		}
	}
	indices := make([]int, 0, len(d.fields))
	for i := range d.fields {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	names := make(map[string]string, len(indices))
	for _, i := range indices {
		c := d.fields[i]
		if previous, duplicate := names[c.metadata.Name]; duplicate {
			d.fail(c.field.Name, "column duplicates "+previous+"; give each persisted field a distinct column name")
		}
		names[c.metadata.Name] = c.field.Name

		if c.metadata.Name == d.core.model.Primary {
			d.core.primary = c
		}
		d.core.columns = append(d.core.columns, c)
		d.core.model.Columns = append(d.core.model.Columns, c.metadata)
		if d.core.model.Sensitive == nil {
			d.core.model.Sensitive = make(map[string]bool)
		}
		d.core.model.Sensitive[c.metadata.Name] = c.sensitive
	}
	for _, c := range d.core.columns {
		if c.open == nil {
			if ormcore.EncryptedType(c.field.Type) {
				d.fail(c.field.Name, "encrypted values require EncryptedTextOf/EncryptedJSONOf (or their nullable forms)")
			}
			continue
		}
		if c.metadata.DatabaseDefault || c.metadata.Name == d.core.model.Primary {
			d.fail(c.field.Name, "encrypted fields cannot be primary keys or have database defaults")
		}
		if key := d.core.primary; key != nil && key.metadata.DatabaseDefault {
			d.fail(c.field.Name, "encrypted fields require an application-assigned primary key")
		}
	}
	configureConventions(d)
	if d.methods.model == nil || d.methods.model(d) {
		configureMutators(d)
	}
	if _, err := d.core.model.ValidateColumns(true); err != nil {
		d.errors = append(d.errors, safeerror.Prefix("orm "+d.core.model.Table, err))
	}
	d.core.err = declarationError(safeerror.Join("operation failed", d.errors...))
	core := d.core
	core.check = sync.OnceValue(func() error {
		errs := []error{core.err}
		for _, c := range core.columns {
			if c.check != nil {
				errs = append(errs, callback.Isolated("validate ORM column "+core.model.Table+"."+c.field.Name, c.check))
			}
		}
		return declarationError(safeerror.Join("operation failed", errs...))
	})
	d.core.selections = querycore.ColumnSelections(d.core.model.Table, d.core.model.Columns)
	d.template = nil
}

func configureConventions(d *declaration) {
	var created, updated, deleted *columnCore
	explicit := false
	explicitDeleted := false
	choose := func(target **columnCore, c *columnCore) {
		if *target != nil && *target != c {
			d.fail(c.field.Name, "timestamp role is already declared by "+(*target).field.Name)
		}
		*target = c
	}

	// Resolve explicit roles before considering conventional field names.
	for _, c := range d.core.columns {
		switch c.role {
		case "created":
			choose(&created, c)
			explicit = true
		case "updated":
			choose(&updated, c)
			explicit = true
		case "deleted":
			choose(&deleted, c)
			explicitDeleted = true
		}
	}
	for _, c := range d.core.columns {
		if c.role != "" {
			continue
		}
		switch c.field.Name {
		case "CreatedAt":
			if created == nil {
				choose(&created, c)
			}
		case "UpdatedAt":
			if updated == nil {
				choose(&updated, c)
			}
		case "DeletedAt":
			if deleted == nil {
				choose(&deleted, c)
			}
		}
	}

	if explicit && d.noTimestamps {
		d.fail("timestamps", "NoTimestamps conflicts with explicit CreatedAtOf/UpdatedAtOf")
	}
	if explicitDeleted && d.noSoftDeletes {
		d.fail("soft deletes", "NoSoftDeletes conflicts with explicit SoftDeleteOf")
	}
	if created != nil && created == updated {
		d.fail("timestamps", "created and updated timestamps must be different columns")
	}
	if !d.noTimestamps && (explicit || created != nil && updated != nil) {
		if created == nil || updated == nil {
			d.fail("timestamps", "declare both creation and update timestamps, or use NoTimestamps()")
		} else {
			for _, c := range []*columnCore{created, updated} {
				if c.role == "" {
					carrier := "CreatedAt"
					if c == updated {
						carrier = "UpdatedAt"
					}
					d.fail(c.field.Name, "managed field requires orm."+carrier+" and orm."+carrier+"Of; ordinary TimeOf is not allowed")
				}
				if !isInstant(c.field.Type) || c.metadata.Nullable || c.kind != codec.TypeDateTime || c.metadata.Name == d.core.model.Primary {
					d.fail(c.field.Name, "managed timestamps require a non-primary time.Time or temporal.DateTime field")
				}
			}
			d.core.model.Timestamps = &querycore.TimestampColumns{Created: created.metadata.Name, Updated: updated.metadata.Name}
		}
	}
	if deleted != nil && !d.noSoftDeletes {
		if deleted.role != "deleted" {
			d.fail(deleted.field.Name, "soft-delete field requires orm.SoftDelete and orm.SoftDeleteOf")
		}
		if !isNullableInstant(deleted.field.Type) || !deleted.metadata.Nullable || deleted.kind != codec.TypeDateTime || deleted.metadata.Name == d.core.model.Primary {
			d.fail(deleted.field.Name, "soft deletion requires a non-primary nullable time.Time or temporal.DateTime field")
		}
		d.core.model.SoftDelete = &querycore.SoftDeleteColumn{Name: deleted.metadata.Name}
	}
}

// NoSoftDeletes disables the DeletedAt convention. Explicit SoftDeleteOf conflicts with this option.
func NoSoftDeletes() Option { return Option{noSoftDeletes: true} }

type tableAttachment interface{ ormAttach(*tableCore) *tableCore }

func attachDeclaration(d *declaration, result reflect.Value) {
	if !d.tableBound {
		d.fail("Table", "TableOf was not called")
	}
	var table reflect.Value
	if result.CanAddr() {
		if _, ok := result.Addr().Interface().(tableAttachment); ok {
			table = result
		}
	}
	// A promoted method on T would hide which embedded field supplies it, so
	// inspect the actual Table field when T is a table schema struct.
	if result.Kind() == reflect.Struct {
		for i := 0; i < result.NumField(); i++ {
			f := result.Type().Field(i)
			v := result.Field(i)
			if f.Anonymous && f.IsExported() && v.CanAddr() {
				if _, ok := v.Addr().Interface().(tableAttachment); ok {
					table = v
					break
				}
			}
		}
	}
	if !table.IsValid() {
		d.fail("Table", "result must embed the Table returned by TableOf")
		return
	}
	old := table.Addr().Interface().(tableAttachment).ormAttach(d.core)
	if old == nil {
		d.fail("Table", "returned table was not assigned from TableOf")
	} else if old != d.core {
		d.fail("Table", "returned table belongs to another declaration")
	}
	if d.methods.table != nil && result.Kind() == reflect.Struct && result.Type() != table.Type() {
		d.methods.table(d, result.Type(), table.Type())
	}
}

func checkShadowedMethods(d *declaration, schema, table reflect.Type) {
	for i := 0; i < schema.NumField(); i++ {
		f := schema.Field(i)
		if f.Anonymous {
			continue
		}
		if _, ok := table.MethodByName(f.Name); ok {
			d.fail(f.Name, "table field shadows a Table method; rename the capability handle")
		}
	}
}

func declarationError(err error) error {
	if err == nil {
		return nil
	}
	return safeerror.Join("operation failed", safeerror.NewFault(fault.Invalid, "invalid orm declaration"), err)
}
