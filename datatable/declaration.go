package datatable

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonshape"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// Action identifies the operation passed to a table authorization callback.
//
// Example: datatable.QueryAction
type Action string

const (
	// QueryAction is passed to Authorize by Query, SimpleQuery, Count and Compile, and so by the query route.
	QueryAction Action = "query"
	// ExportAction is passed to Authorize when an export ticket is requested and when an export file is generated.
	ExportAction Action = "export"
	// InspectAction is passed to Authorize when Table.Inspect asks for the table's description.
	InspectAction Action = "inspect"
)

// Spec binds one row contract to server-owned authorization and row scope.
// Columns declare every row field: displayed columns, Hidden fields and
// DynamicColumn fields, whose slots are each bound once in Dynamic. Source must return the
// complete unpaginated base source, before any selection, with mandatory tenant,
// visibility and soft-delete policy already applied; the table selects its
// columns from it. Authorize is mandatory even for explicitly public/system
// reports. A is trusted server context, never decoded from Request. Use
// auth.Guard[M] when binding an authenticated policy. Stable orders must
// uniquely identify a result (including grouped/joined rows).
//
// Example: var spec datatable.Spec[User, UserRow, Actor]
type Spec[S, R, A any] struct {
	// ID names the table; it must be a semantic identifier and also forms the route path and route ID.
	ID contract.TableID
	// Row is the JSON contract of one row.
	Row contract.JSON[R]
	// Columns declares every row field: displayed columns, hidden fields and dynamic column slots; at least one must be displayed.
	Columns []ColumnRegistration[S, R]
	// Dynamic binds each dynamic column slot declared in Columns exactly once.
	Dynamic []DynamicBinding[S, A]
	// Filters declares extra named filters that are not displayed columns; a filter on a displayed column is declared with that column, and a name equal to a displayed column is refused.
	Filters []FilterRegistration[S]
	// RequestFilters declares named rules resolved with the operation transaction and trusted authority.
	RequestFilters []RequestFilterRegistration[S, A]
	// DefaultSort orders results when the request gives no sort; each entry must name a sortable column.
	DefaultSort []Sort
	// Stable is the ordering appended after the requested sort so results have a unique order; at least one entry is required.
	Stable []expr.ProjectionOrder[S]
	// Authorize decides whether the trusted context may perform the Action; it is required.
	Authorize func(context.Context, A, Action) error
	// Source returns the unpaginated base source for the trusted context A, with tenant, visibility and soft-delete policy already applied.
	Source func(context.Context, A) (rows.SelectionSource[S], error)
	// Exports enables CSV and XLSX export; at least one column must then be exportable.
	Exports bool
}

type tableIdentity struct{ marker byte }

// Table retains an immutable, typed table declaration and its authorization policy.
//
// Example: datatable.Define(spec)
type Table[S, R, A any] struct{ definition *tableDefinition[S, R, A] }
type tableDefinition[S, R, A any] struct {
	identity       *tableIdentity
	metadata       tableMetadata
	row            contract.JSON[R]
	authorize      func(context.Context, A, Action) error
	source         func(context.Context, A) (rows.SelectionSource[S], error)
	plan           rows.FoundryPlan[S, R]
	dynamic        []func(context.Context, A) rows.FoundryDynamicExpression[S]
	stable         []expr.ProjectionOrder[S]
	columns        []columnExecution[S, R]
	filters        map[string]func(Operator, []string) (condition[S], error)
	requestFilters map[string]RequestFilterRegistration[S, A]
	err            error
}

// NamedFilterInfo describes one named filter for the shared client manifest.
//
// Example: datatable.NamedFilterInfo{Name: "email", Label: "members.email"}
type NamedFilterInfo struct {
	// Name is what a request puts in Filter.Column to apply this filter; it is never a displayed column.
	Name string `json:"name"`
	// Label is the message key a client shows on the filter control.
	Label i18n.MessageKey `json:"label"`
	// Filter describes the phase, value codec and operators this filter accepts.
	Filter FilterInfo `json:"filter"`
}

// Description is the table contribution to the shared client manifest. Row and
// Request schemas originate from their typed contracts. No second TS schema is
// inferred from SQL, model fields, column names or arbitrary reflection.
//
// Example: table.Description()
type Description struct {
	ID      contract.TableID `json:"id"`
	Row     contract.Schema  `json:"row"`
	Request contract.Schema  `json:"request"`
	// Page derives from the canonical numbered response for Row.
	Page        contract.Schema   `json:"page"`
	Columns     []ColumnInfo      `json:"columns"`
	Filters     []NamedFilterInfo `json:"filters,omitempty"`
	DefaultSort []Sort            `json:"default_sort,omitempty"`
	Exports     bool              `json:"exports"`
}

// Define snapshots a typed table specification and retains declaration errors instead
// of returning them; the call itself never fails. Table.Validate and Table.Description,
// and datatable.Compile, return the retained error, and NewRegistry (and so datatable.New) refuses
// the table's Registration with it.
//
// Example: datatable.Define(spec)
func Define[S, R, A any](spec Spec[S, R, A]) Table[S, R, A] {
	d := &tableDefinition[S, R, A]{identity: &tableIdentity{}, row: spec.Row, authorize: spec.Authorize, source: spec.Source, stable: slices.Clone(spec.Stable)}
	d.metadata.info.ID = spec.ID
	d.err = d.initialize(spec)
	return Table[S, R, A]{definition: d}
}
func (d *tableDefinition[S, R, A]) initialize(spec Spec[S, R, A]) error {
	// MaxColumns bounds the displayed columns. Hidden fields each bind a distinct
	// row struct field, which bounds them.
	displayed := 0
	for _, registration := range spec.Columns {
		if !registration.declaration.hidden {
			displayed++
		}
	}
	if !identifier.Semantic(string(spec.ID)) || spec.Authorize == nil || spec.Source == nil || displayed == 0 || displayed > MaxColumns || len(spec.Filters)+len(spec.RequestFilters) > MaxColumns || len(spec.Stable) == 0 || len(spec.Stable) > MaxSorts {
		return invalid("invalid datatable declaration")
	}
	for _, order := range spec.Stable {
		if nilvalue.Is(order) {
			return invalid("stable ordering requires typed expressions")
		}
	}
	row, err := spec.Row.Description()
	if err != nil {
		return err
	}
	columns := make([]columnMetadataDeclaration, 0, len(spec.Columns))
	filters := make([]filterMetadataDeclaration, 0, len(spec.Filters))
	d.filters = make(map[string]func(Operator, []string) (condition[S], error))
	for _, registration := range spec.Columns {
		c := registration.declaration
		if c.hidden {
			continue
		}
		metadata := columnMetadataDeclaration{name: c.name, label: c.label, sortable: c.order != nil, searchable: c.searchable, exportable: c.cell != nil, cellInfo: c.cellInfo, err: c.err}
		execution := columnExecution[S, R]{order: c.order, cell: c.cell}
		if c.filter != nil {
			f := c.filter
			execution.filter = f.build
			metadata.filter = &filterMetadataDeclaration{name: f.name, label: f.label, info: f.info, hasBuilder: f.build != nil, err: f.err}
			d.filters[f.name] = f.build
		}
		columns = append(columns, metadata)
		d.columns = append(d.columns, execution)
	}
	for _, registration := range spec.Filters {
		f := registration.declaration
		filters = append(filters, filterMetadataDeclaration{name: f.name, label: f.label, info: f.info, hasBuilder: f.build != nil, err: f.err})
		d.filters[f.name] = f.build
	}
	if len(spec.RequestFilters) > 0 {
		d.metadata.requestFilters = make(map[string]bool, len(spec.RequestFilters))
		d.requestFilters = make(map[string]RequestFilterRegistration[S, A], len(spec.RequestFilters))
		for _, f := range spec.RequestFilters {
			for _, c := range spec.Columns {
				if c.declaration.hidden && c.declaration.name == f.metadata.name {
					return safeerror.NewFault(fault.Duplicate, "extra filter overlaps a hidden column")
				}
			}
			filters = append(filters, f.metadata)
			d.metadata.requestFilters[f.metadata.name] = true
			d.requestFilters[f.metadata.name] = f
		}
	}
	page, err := pagination.NumberedJSON(spec.Row).Description()
	if err != nil {
		return err
	}
	d.metadata.info.Page = page
	if err := d.metadata.initialize(spec.ID, row, spec.Row.DescribeScalarProperty, columns, filters, spec.DefaultSort, spec.Exports); err != nil {
		return err
	}
	// Displayed column errors were reported above in declaration order; hidden
	// field errors precede binding, slot and plan errors.
	for _, registration := range spec.Columns {
		if c := registration.declaration; c.hidden && c.err != nil {
			return c.err
		}
	}
	if err := d.pairDynamic(spec); err != nil {
		return err
	}
	properties, err := rowProperties(reflect.TypeFor[R]())
	if err != nil {
		return err
	}
	var misbound error
	plan, err := rows.FoundryBuildPlan(sqlowner.Queries(), func(pb rows.FoundryPlanBuilder[S, R], row *R) {
		for _, registration := range spec.Columns {
			c := registration.declaration
			if index := c.bind(pb, row); misbound == nil {
				misbound = properties.check(index, c.name)
			}
		}
	})
	if misbound != nil {
		return misbound
	}
	if err != nil {
		return err
	}
	d.plan = plan
	return nil
}

// pairDynamic pairs every DynamicColumn slot with exactly one Dynamic binding,
// without invoking any builder, and requires every column to carry its binding.
func (d *tableDefinition[S, R, A]) pairDynamic(spec Spec[S, R, A]) error {
	var slots map[any]int
	for _, registration := range spec.Columns {
		c := registration.declaration
		if c.bind == nil {
			return invalid("datatable column is missing its SQL selection binding")
		}
		if c.dynamicSlot == nil {
			continue
		}
		if slots == nil {
			slots = make(map[any]int)
		}
		if _, exists := slots[c.dynamicSlot]; exists {
			return safeerror.NewFault(fault.Duplicate, "dynamic column slot is repeated")
		}
		slots[c.dynamicSlot] = len(slots)
	}
	if len(spec.Dynamic) != len(slots) {
		return invalid("every dynamic column slot must be bound exactly once in Dynamic")
	}
	if len(slots) == 0 {
		return nil
	}
	d.dynamic = make([]func(context.Context, A) rows.FoundryDynamicExpression[S], len(slots))
	for _, binding := range spec.Dynamic {
		if binding.err != nil {
			return binding.err
		}
		index, ok := slots[binding.slot]
		if !ok || binding.build == nil || d.dynamic[index] != nil {
			return invalid("Dynamic binding does not match a declared dynamic column slot")
		}
		d.dynamic[index] = binding.build
	}
	return nil
}

// rowFieldProperties holds the JSON property name of each direct struct field of
// a row, empty when the field has none.
type rowFieldProperties []string

// rowProperties applies the shared runtime JSON field rules to a row type once
// per declaration.
func rowProperties(typ reflect.Type) (rowFieldProperties, error) {
	if typ.Kind() != reflect.Struct {
		return nil, invalid("datatable row must be a struct")
	}
	collected, err := jsonshape.Collect(typ, jsonshape.ReflectAdapter(nil))
	if err != nil {
		return nil, invalid("datatable row has an invalid or ambiguous JSON field declaration")
	}
	properties := make(rowFieldProperties, typ.NumField())
	for _, property := range collected {
		if len(property.Index) == 1 {
			properties[property.Index[0]] = property.Name
		}
	}
	return properties, nil
}

// check requires a binding's name to equal the JSON property of the struct field
// its pointer addresses. A negative index bound nothing; the plan reports why.
func (p rowFieldProperties) check(index int, name string) error {
	if index < 0 || index >= len(p) || p[index] == name {
		return nil
	}
	if p[index] == "" {
		return invalid(fmt.Sprintf("row field binding %q addresses a struct field without a JSON property", name))
	}
	return invalid(fmt.Sprintf("row field binding %q addresses JSON property %q", name, p[index]))
}

// Validate reports declaration errors without acquiring query or export resources.
func (t Table[S, R, A]) Validate() error {
	if t.definition == nil || t.definition.identity == nil {
		return invalid("datatable is not defined")
	}
	return t.definition.err
}

// ID returns the declared table identifier, or empty for an undefined table.
func (t Table[S, R, A]) ID() contract.TableID {
	if t.definition == nil {
		return ""
	}
	return t.definition.metadata.info.ID
}

// Description returns an owned inspection snapshot after validating the declaration.
func (t Table[S, R, A]) Description() (Description, error) {
	if err := t.Validate(); err != nil {
		return Description{}, err
	}
	return t.definition.metadata.description()
}

// clientDescription is Description with the enum labels of the named filters, which the copy in Description
// loses. The endpoint of a table brings the enums of its row to the client; a named filter may have its own.
func (t Table[S, R, A]) clientDescription() (Description, error) {
	result, err := t.Description()
	if err != nil {
		return Description{}, err
	}
	for i, filter := range t.definition.metadata.info.Filters {
		if filter.Filter.Scalar.Syntax != foundryhttp.EnumURLSyntax {
			continue
		}
		if result.Filters[i].Filter, err = cloneFilterInfo(filter.Filter); err != nil {
			return Description{}, err
		}
	}
	return result, nil
}

// Registration retains a table's identity and validation for manager registration.
//
// Example: table.Registration()
type Registration struct {
	identity *tableIdentity
	id       contract.TableID
	exports  bool
	validate func() error
	describe func() (Description, error)
}

// Registration captures this table's identity for registration with a manager.
func (t Table[S, R, A]) Registration() Registration {
	if t.definition == nil {
		return Registration{}
	}
	return Registration{identity: t.definition.identity, id: t.ID(), exports: t.definition.metadata.info.Exports, validate: t.Validate, describe: t.clientDescription}
}

// Registry owns the validated set of table registrations indexed by their typed identifiers.
//
// Example: datatable.NewRegistry(table.Registration())
type Registry struct {
	entries map[contract.TableID]Registration
}

// NewRegistry validates and snapshots table registrations, rejecting duplicate identifiers.
//
// Example: datatable.NewRegistry(registrations...)
func NewRegistry(registrations ...Registration) (*Registry, error) {
	if len(registrations) > 1024 {
		return nil, invalid("too many datatables")
	}
	r := &Registry{entries: make(map[contract.TableID]Registration, len(registrations))}
	for _, item := range registrations {
		if item.identity == nil || item.validate == nil || item.describe == nil {
			return nil, invalid("invalid datatable registration")
		}
		if err := item.validate(); err != nil {
			return nil, err
		}
		if _, exists := r.entries[item.id]; exists {
			return nil, safeerror.NewFault(fault.Duplicate, "datatable ID is already registered")
		}
		r.entries[item.id] = item
	}
	return r, nil
}

// Validate reports an uninitialized registry without invoking table callbacks.
func (r *Registry) Validate() error {
	if r == nil || r.entries == nil {
		return invalid("datatable registry is not initialized")
	}
	return nil
}

// Descriptions returns owned table descriptions in stable identifier order.
func (r *Registry) Descriptions() ([]Description, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	ids := make([]contract.TableID, 0, len(r.entries))
	for id := range r.entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	result := make([]Description, 0, len(ids))
	for _, id := range ids {
		info, err := r.entries[id].describe()
		if err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	return result, nil
}
func validName(name string) bool {
	return len(name) > 0 && len(name) <= 128 && utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 })
}

func cloneScalar(info foundryhttp.URLScalarInfo) (foundryhttp.URLScalarInfo, error) {
	return info.Normalize()
}
func cloneFilterInfo(info FilterInfo) (FilterInfo, error) {
	var err error
	info.Scalar, err = cloneScalar(info.Scalar)
	info.Operators = slices.Clone(info.Operators)
	return info, err
}
func sameScalar(typ contract.Type, filter FilterInfo) bool {
	scalar := filter.Scalar.Value
	if typ.Nullable != filter.Nullable || typ.Kind != scalar.Kind || typ.Format != scalar.Format || typ.Bits != scalar.Bits || typ.Signed != scalar.Signed {
		return false
	}
	if len(typ.Cases) != len(scalar.Cases) {
		return false
	}
	for i := range typ.Cases {
		if string(typ.Cases[i]) != string(scalar.Cases[i]) {
			return false
		}
	}
	return true
}
func searchOperator(info FilterInfo) Operator {
	if slices.Contains(info.Operators, InsensitiveContains) {
		return InsensitiveContains
	}
	if slices.Contains(info.Operators, Contains) {
		return Contains
	}
	return ""
}
