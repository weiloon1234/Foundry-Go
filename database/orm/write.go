package orm

import (
	"context"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"slices"
	"time"
	"unsafe"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Insert creates and hydrates one model. Example: orm.Insert(ctx, tx, Orders.Table, orm.Set(Orders.TotalCents, 10), orm.Set(Orders.BuyerID, buyer)).
func Insert[M any, K comparable](ctx context.Context, tx database.Transactor, t Table[M, K], as ...Assignment[M]) (M, error) {
	return writeOne[M](ctx, tx, newQuery(t.core), querycore.InsertModel, as)
}

// UpdateAll patches every matching row with one statement and returns their number.
// It runs no per-model hooks, observers or audit. When the model has any, or a wrapper
// of the executor cannot prove that there are none, the call is refused with
// fault.Invalid before any SQL; wrap the query in WithoutModelHooks to accept that.
// Example: orm.UpdateAll(ctx, tx, Orders.Query().Where(orm.Eq(Orders.TotalCents, 0)), orm.Set(Orders.TotalCents, 1)).
func UpdateAll[M any](ctx context.Context, tx database.Transactor, q Query[M], as ...Assignment[M]) (int64, error) {
	return writeAll(ctx, tx, q.state, querycore.UpdateModel, as)
}

// DeleteAll removes matching rows with one statement, respecting soft deletion, and
// returns their number. It runs no per-model hooks, observers or audit. When the model
// has any, or a wrapper of the executor cannot prove that there are none, the call is
// refused with fault.Invalid before any SQL; wrap the query in WithoutModelHooks to
// accept that. Example: orm.DeleteAll(ctx, tx, Orders.Query().Where(orm.Eq(Orders.ID, id))).
func DeleteAll[M any](ctx context.Context, tx database.Transactor, q Query[M]) (int64, error) {
	return writeAll[M](ctx, tx, q.state, querycore.DeleteModel, nil)
}

// WriteError preserves a candidate when persistence needs reconciliation. Example: errors.As(err,&writeError).
type WriteError[R any] struct {
	cause     error
	candidate R
}

// Error omits model values. Example: writeError.Error().
func (e *WriteError[R]) Error() string {
	return "model write requires transaction outcome reconciliation"
}

// GoString omits model values. Example: fmt.Sprintf("%#v",writeError).
func (e *WriteError[R]) GoString() string { return e.Error() }

// Unwrap retains the original transaction outcome. Example: errors.As(writeError, &databaseError).
func (e *WriteError[R]) Unwrap() error { return e.cause }

// Candidate is reconciliation data, not proof of persistence. Example: writeError.Candidate().
func (e *WriteError[R]) Candidate() R { return e.candidate }

type writePlan struct {
	statementFailure *ormcore.InsertFailure
	query            queryState
	kind             querycore.MutationKind
	assignments      []querycore.MutationAssignment
	many             bool
	adjust           *querycore.Adjustment
	bounded          bool
	boundIndex       int
	batch            [][]querycore.MutationAssignment
	returnLimit      int
	conflict         *querycore.Conflict
}

func modelWriteLock(kind querycore.MutationKind) querycore.LockStrength {
	// Primary keys cannot be assigned here; NO KEY UPDATE still blocks concurrent writers.
	if kind.SqlKind() == querycore.UpdateModel {
		return querycore.LockNoKeyUpdate
	}
	return querycore.LockUpdate
}

func planWrite[M any](q queryState, kind querycore.MutationKind, as []Assignment[M], many bool, deferIdentity ...bool) (writePlan, error) {
	if err := validateQuery(q); err != nil {
		return writePlan{}, err
	}
	if !many && q.ast.SkipModelHooks {
		return writePlan{}, invalid("WithoutModelHooks is only an acknowledgement for set writes")
	}
	p := writePlan{query: q, kind: kind, many: many, assignments: make([]querycore.MutationAssignment, 0, len(as))}
	for _, a := range as {
		if a.err != nil {
			return writePlan{}, a.err
		}
		if a.owner != q.table {
			return writePlan{}, invalid("assignment belongs to a different table declaration")
		}
		if a.adjust != nil {
			if kind != querycore.UpdateModel || p.adjust != nil {
				return writePlan{}, invalid("update accepts one numeric adjustment")
			}
			for _, field := range q.table.mutators {
				if field.Column == a.adjust.Field.Column {
					return writePlan{}, invalid("numeric adjustment cannot bypass a Go mutator")
				}
			}
			p.adjust = a.adjust
			if a.guard != nil {
				p.bounded = true
				p.boundIndex = len(p.query.ast.Predicates)
				p.query.ast.Predicates = append(slices.Clone(p.query.ast.Predicates), a.guard)
			}
		} else {
			p.assignments = append(p.assignments, a.core)
		}
	}
	if many && querycore.HasEncryptedAssignments(p.assignments) {
		return writePlan{}, querycore.SetEncryptedError()
	}
	if kind == querycore.DeleteModel && q.ast.HasSoftDeletes() {
		p.kind = querycore.SoftDeleteModel
		if p.query.ast.SoftDeleteScope == querycore.TrashedRecords {
			p.query.ast.Predicates = append(slices.Clone(q.ast.Predicates), q.ast.DeletionPredicate(querycore.IsNull))
		} else {
			p.query.ast.SoftDeleteScope = querycore.ActiveRecords
		}
	}
	if kind == querycore.RestoreModel {
		p.query.ast.SoftDeleteScope = querycore.TrashedRecords
	}
	if (kind == querycore.SoftDeleteModel || kind == querycore.RestoreModel || kind == querycore.ForceDeleteModel) && !q.ast.HasSoftDeletes() {
		return writePlan{}, invalid("operation requires soft deletes")
	}
	// Relation templates validate shape before selecting concrete pivot identities.
	// Final compilation still requires a primary equality for every per-model write.
	requireIdentity := !many && !(len(deferIdentity) == 1 && deferIdentity[0])
	c, err := p.query.ast.WriteCompiler(p.kind.SqlKind(), requireIdentity, len(p.query.relations) > 0)
	if err != nil {
		return writePlan{}, err
	}
	assigned, err := p.query.ast.ValidateMutationShape(p.kind, p.assignments, &c)
	if err != nil {
		return writePlan{}, err
	}
	if p.adjust != nil {
		if err := p.query.ast.ValidateAdjustment(p.adjust, &c, assigned); err != nil {
			return writePlan{}, err
		}
	}
	return p, nil
}
func (p writePlan) needsClock() bool {
	return p.kind.SqlKind() != querycore.DeleteModel && (p.query.table.model.Timestamps != nil || p.kind == querycore.SoftDeleteModel)
}
func (p writePlan) conventions(ctx context.Context, source clock.Clock) (writePlan, error) {
	return p.conventionsFor(ctx, source, p.present, true)
}

func (p writePlan) conventionsFor(ctx context.Context, source clock.Clock, present func(string) bool, generateKey bool) (writePlan, error) {
	if p.batch != nil {
		if p.needsClock() {
			if source == nil {
				return p, invalid("managed timestamps require the owning application clock")
			}
			source = fixedNow{source.Now()}
		}
		batch := make([][]querycore.MutationAssignment, len(p.batch))
		for i, row := range p.batch {
			item := p
			item.batch = nil
			item.conflict = nil
			item.assignments = row
			current, err := item.conventions(ctx, source)
			if err != nil {
				return p, err
			}
			batch[i] = current.assignments
		}
		p.batch = batch
		return p.withConflictTimestamp(), nil
	}
	p.assignments = slices.Clone(p.assignments)
	if p.kind == querycore.InsertModel && generateKey {
		for _, c := range p.query.table.columns {
			if c.metadata.Name == p.query.table.model.Primary && !c.metadata.DatabaseDefault && c.uuid && (c.mutator.Input == nil || c.mutator.Input == c.field.Type) && !p.present(c.metadata.Name) {
				id, err := model.NewIDAt[struct{}](time.Now())
				if err != nil {
					return p, err
				}
				if err = p.setAutomatic(c.metadata.Name, id.String()); err != nil {
					return p, err
				}
			}
		}
	}
	if p.kind == querycore.RestoreModel {
		if err := p.setAutomatic(p.query.table.model.SoftDelete.Name, nil); err != nil {
			return p, err
		}
	}
	if !p.needsClock() {
		return p, nil
	}
	if source == nil || ctx == nil {
		return p, invalid("managed timestamps require the owning application clock")
	}
	if err := ctx.Err(); err != nil {
		return p, err
	}
	now := source.Now().UTC().Truncate(time.Microsecond)
	if err := ctx.Err(); err != nil {
		return p, err
	}
	if _, err := codec.Time().Bind(now); err != nil {
		return p, err
	}
	if p.kind == querycore.SoftDeleteModel {
		if err := p.setAutomatic(p.query.table.model.SoftDelete.Name, now); err != nil {
			return p, err
		}
	}
	if ts := p.query.table.model.Timestamps; ts != nil {
		if p.kind == querycore.InsertModel && !present(ts.Created) {
			if err := p.setAutomatic(ts.Created, now); err != nil {
				return p, err
			}
		}
		if err := p.setAutomatic(ts.Updated, now); err != nil {
			return p, err
		}
	}
	return p.withConflictTimestamp(), nil
}
func (p writePlan) present(name string) bool {
	return slices.ContainsFunc(p.assignments, func(a querycore.MutationAssignment) bool { return a.Field.Column == name })
}
func (p *writePlan) setAutomatic(name string, raw any) error {
	for _, c := range p.query.table.columns {
		if c.metadata.Name == name {
			v, err := c.automatic(raw)
			if err != nil {
				return err
			}
			a := querycore.MutationAssignment{Field: querycore.FieldRef{Table: p.query.ast.Table, Column: name}, AssignmentValue: v}
			for i, old := range p.assignments {
				if old.Field.Column == name {
					p.assignments[i] = a
					return nil
				}
			}
			p.assignments = append(p.assignments, a)
			return nil
		}
	}
	return invalid("automatic assignment has no declared codec")
}

// validateAssignments is shared by effective-draft preflight and final compilation.
// It checks shape/required fields without binding, mutating or sealing values.
func (p writePlan) validateAssignments(c *querycore.Compiler) (map[string]querycore.MutationAssignment, error) {
	if p.adjust == nil {
		return p.query.ast.ValidateMutation(p.kind, p.assignments, c)
	}
	assigned, err := p.query.ast.ValidateMutationShape(p.kind, p.assignments, c)
	if err != nil {
		return nil, err
	}
	if err = p.query.ast.ValidateAdjustment(p.adjust, c, assigned); err != nil {
		return nil, err
	}
	return assigned, nil
}
func (p writePlan) validateEffective() error {
	c, err := p.compilerQuery().WriteCompiler(p.kind.SqlKind(), !p.many, len(p.query.relations) > 0)
	if err != nil {
		return err
	}
	if err := p.validateConflict(&c); err != nil {
		return err
	}
	if p.batch != nil {
		for _, row := range p.batch {
			if _, err = p.query.ast.ValidateMutation(querycore.InsertModel, row, &c); err != nil {
				return err
			}
		}
		return nil
	}
	_, err = p.validateAssignments(&c)
	return err
}

func (p writePlan) compile() (querycore.Statement, error) {
	c, err := p.compilerQuery().WriteCompiler(p.kind.SqlKind(), !p.many, len(p.query.relations) > 0)
	if err != nil {
		return querycore.Statement{}, err
	}
	if err := p.validateConflict(&c); err != nil {
		return querycore.Statement{}, err
	}
	if p.batch != nil {
		return p.compileBatch(c)
	}

	assigned, err := p.validateAssignments(&c)
	if err != nil {
		return querycore.Statement{}, err
	}

	node := p.query.ast.ModelSelect(p.query.table.selections)
	if p.kind == querycore.InsertModel {
		union := make(map[string]bool, len(assigned))
		for name := range assigned {
			union[name] = true
		}
		return p.query.ast.CompileInsert(c, []map[string]querycore.MutationAssignment{assigned}, union, node, nil)
	}
	return p.query.ast.CompileMutation(c, node, p.kind, p.assignments, assigned, p.adjust, p.many && p.returnLimit == 0)
}
func writeOne[M any](ctx context.Context, writer database.Transactor, q queryState, kind querycore.MutationKind, as []Assignment[M]) (M, error) {
	if err := writeContext(ctx, writer); err != nil {
		return *new(M), err
	}
	p, err := planWrite(q, kind, as, false)
	if err != nil {
		return *new(M), err
	}
	var candidate M
	present := false
	err, reconcile := executeWrite(ctx, writer, p, func(row database.Row) error {
		var item M
		if err := hydrate(q.table, row, unsafe.Pointer(&item)); err != nil {
			return err
		}
		candidate = item
		present = true
		return nil
	}, nil, modelCallbacks(q.table, unsafe.Pointer(&candidate)))
	if err != nil {
		if present && reconcile {
			return *new(M), writeFailure(err, candidate)
		}
		return *new(M), err
	}
	return candidate, nil
}
func writeAll[M any](ctx context.Context, writer database.Transactor, q queryState, kind querycore.MutationKind, as []Assignment[M]) (int64, error) {
	if err := writeContext(ctx, writer); err != nil {
		return 0, err
	}
	p, err := planWrite(q, kind, as, true)
	if err != nil {
		return 0, err
	}
	return executeWriteAll(ctx, writer, p)
}

// Set-based execution has no model-valued output. Keep observer and outcome
// handling in this owner instead of instantiating it for every model.
func executeWriteAll(ctx context.Context, writer database.Transactor, p writePlan) (int64, error) {
	set, known := ownerObservers(writer)
	if !p.query.ast.SkipModelHooks && (p.query.table.hooks != nil || !known || p.query.table.observed(set, p.kind)) {
		return 0, invalid("set-based writes skip per-model hooks and observers; acknowledge with WithoutModelHooks")
	}
	var count int64
	err, reconcile := executeWrite(ctx, writer, p, nil, &count, nil)
	if err != nil {
		if reconcile {
			return 0, writeFailure(err, count)
		}
		return 0, err
	}
	return count, nil
}
func executeWrite(ctx context.Context, writer database.Transactor, p writePlan, scan func(database.Row) error, count *int64, callbacks *writeCallbacks) (error, bool) {
	if ctx == nil || writer == nil {
		return invalid("write requires a context and transactor"), false
	}
	if err := ctx.Err(); err != nil {
		return err, false
	}
	p.query.ast.ScopeContext = ctx
	set, known := ownerObservers(writer)
	hooked := callbacks != nil && (!known || callbacks.needed(set, p.kind))
	// Exact pool owners can confirm a single INSERT without an explicit transaction.
	if p.kind == querycore.InsertModel && p.conflict == nil && !p.many && !p.encrypted() && !p.mutated() && !hooked {
		switch owner := writer.(type) {
		case *database.DB:
			if owner == nil {
				return invalid("nil transactor"), false
			}
			return autocommit(ctx, p, owner.Clock(), owner.FoundryAutocommitQuery, scan)
		case database.PrimaryExecutor:
			return autocommit(ctx, p, owner.Clock(), owner.FoundryAutocommitQuery, scan)
		}
	}
	prepared, err := precompileWrite(ctx, p, hooked)
	if err != nil {
		return err, false
	}
	completed := false
	err = writer.Transaction(ctx, func(tx *database.Tx) error {
		if err := writeInTransaction(ctx, tx, p, prepared, hooked, scan, count, callbacks); err != nil {
			return err
		}
		completed = true
		return nil
	})
	if err != nil && completed {
		return inspectOutcome(err, false)
	}
	if err == nil && !completed {
		return invalid("transactor returned without a successful write"), false
	}
	return err, false
}
func precompileWrite(ctx context.Context, p writePlan, hooked bool) (querycore.Statement, error) {
	var prepared querycore.Statement
	var err error
	if !p.needsClock() && !p.encrypted() && !p.mutated() && !hooked {
		p, err = p.conventions(ctx, nil)
		if err == nil {
			prepared, err = p.compile()
		}
		if err != nil {
			return querycore.Statement{}, err
		}
	}
	return prepared, nil
}

func writeInTransaction(ctx context.Context, tx *database.Tx, p writePlan, prepared querycore.Statement, hooked bool, scan func(database.Row) error, count *int64, callbacks *writeCallbacks) error {
	if tx == nil {
		return invalid("transactor supplied no transaction")
	}
	if hooked {
		if err := callbacks.before(ctx, tx, &p); err != nil {
			return err
		}
		ctx = p.query.ast.ScopeContext
	}
	s := prepared
	if p.needsClock() || p.encrypted() || p.mutated() || hooked {
		current, e := p.conventions(ctx, tx.Clock())
		if e != nil {
			return e
		}
		if e = current.validateEffective(); e != nil {
			return e
		}
		current, e = current.mutate(ctx)
		if e != nil {
			return e
		}
		current, e = current.seal(ctx, tx)
		if e != nil {
			return e
		}
		p = current
		s, e = current.compile()
		if e != nil {
			return e
		}
	}
	if p.many && p.returnLimit == 0 {
		result, e := tx.Exec(s.Context(ctx), s.SQLText, s.Bindings...)
		if e != nil {
			return e
		}
		*count = result.RowsAffected
	} else {
		rows, e := ormcore.InsertRows(ctx, tx, s, p.statementFailure)
		if e != nil {
			return e
		}
		if p.returnLimit > 0 {
			n := 0
			e = consumeMany(ctx, rows, func(row database.Row) error {
				n++
				if n > p.returnLimit {
					return invalid("relation write exceeds its row limit")
				}
				return scan(row)
			})
		} else {
			e = p.returning(ctx, tx, rows, scan)
		}
		if e != nil {
			return e
		}
	}
	if hooked {
		if err := callbacks.after(ctx, tx, p); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func returning(ctx context.Context, rows rowSource, scan func(database.Row) error) error {
	return returningN(ctx, rows, scan, 1)
}
func returningN(ctx context.Context, rows rowSource, scan func(database.Row) error, expected int) error {
	n, err := returningCount(ctx, rows, scan, expected)
	if err == nil && n < expected {
		return querycore.DatabaseFailure("model write returned too few rows", database.NotFound)
	}
	return err
}
func returningCount(ctx context.Context, rows rowSource, scan func(database.Row) error, expected int) (int, error) {
	if expected > 1 {
		returned := &returnedRows{scan: scan, expected: expected}
		err := consumeMany(ctx, rows, returned.decode)
		return returned.count, err
	}
	// Most writes return one row: this one stays on the stack.
	returned := returnedRows{scan: scan, expected: expected}
	err := consume(ctx, rows, returned.decode)
	return returned.count, err
}

// returnedRows counts the rows of a model write and refuses more than it expects.
type returnedRows struct {
	scan            func(database.Row) error
	expected, count int
}

func (r *returnedRows) decode(row database.Row) error {
	if r.count >= r.expected {
		return querycore.DatabaseFailure("model write returned too many rows", database.TooManyRows)
	}
	r.count++
	return r.scan(row)
}

func (p writePlan) returnCount() int {
	if p.batch != nil {
		return len(p.batch)
	}
	return 1
}

type fixedNow struct{ instant time.Time }

// Now returns the captured instant used throughout this write.
func (c fixedNow) Now() time.Time { return c.instant }

func (p writePlan) compileBatch(c querycore.Compiler) (querycore.Statement, error) {
	rows := make([]map[string]querycore.MutationAssignment, len(p.batch))
	union := map[string]bool{}
	for i, row := range p.batch {
		assigned, err := p.query.ast.ValidateMutation(querycore.InsertModel, row, &c)
		if err != nil {
			return querycore.Statement{}, err
		}
		rows[i] = assigned
		for name := range assigned {
			union[name] = true
		}
	}
	if len(union) == 0 && len(rows) > 1 {
		union[p.query.table.model.Primary] = true
	}
	if len(rows) > 0 && len(union) > querycore.MaxParameters/len(rows) {
		return querycore.Statement{}, invalid("model insert exceeds its cell bound")
	}
	node := p.query.ast.ModelSelect(p.query.table.selections)
	if p.conflict != nil {
		node = p.conflict.Dependencies(node)
	}
	return p.query.ast.CompileInsert(c, rows, union, node, p.conflict)
}

// InsertMany inserts one bounded atomic batch and hydrates RETURNING rows.
// Mutators run; per-model hooks, observers and audit are skipped.
func InsertMany[M any, K comparable](ctx context.Context, tx database.Transactor, t Table[M, K], rows [][]Assignment[M]) ([]M, error) {
	return insertMany[M](ctx, tx, newQuery(t.core), rows, nil)
}
func insertMany[M any](ctx context.Context, writer database.Transactor, q queryState, rows [][]Assignment[M], policy *conflictPolicy) ([]M, error) {
	if err := writeContext(ctx, writer); err != nil {
		return nil, err
	}
	// Upsert explicitly skips per-model callbacks; an acknowledgement is redundant.
	if policy != nil {
		q.ast.SkipModelHooks = false
	}
	q.ast.ScopeContext = ctx

	if err := validateQuery(q); err != nil {
		return nil, err
	}
	if len(rows) > querycore.MaxInsertRows {
		return nil, invalid("model insert exceeds its row bound")
	}
	p := writePlan{query: q, kind: querycore.InsertModel, batch: make([][]querycore.MutationAssignment, len(rows))}
	p, err := p.withConflict(policy)
	if err != nil {
		return nil, err
	}
	rowQuery := q
	rowQuery.ast = p.compilerQuery()
	cells := 0
	for i, row := range rows {
		cells += len(row)
		if cells > querycore.MaxParameters {
			return nil, invalid("model insert exceeds its cell bound")
		}
		item, err := planWrite(rowQuery, querycore.InsertModel, row, false)
		if err != nil {
			return nil, err
		}
		p.batch[i] = item.assignments
	}
	p, err = p.withAssigned(policy)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		_, err := p.compile()
		return []M{}, err
	}
	items := make([]M, 0, len(rows))
	err, reconcile := executeWrite(ctx, writer, p, func(row database.Row) error {
		var item M
		if err := hydrate(q.table, row, unsafe.Pointer(&item)); err != nil {
			return err
		}
		items = append(items, item)
		return nil
	}, nil, nil)
	if err != nil {
		if reconcile && len(items) > 0 {
			return nil, writeFailure(err, items)
		}
		return nil, err
	}
	return items, nil
}

type autocommitQuery func(sqlowner.AutocommitSeal, context.Context, string, ...any) (*database.Rows, error)

func autocommit(ctx context.Context, p writePlan, source clock.Clock, send autocommitQuery, scan func(database.Row) error) (error, bool) {
	p, err := p.conventions(ctx, source)
	if err != nil {
		return err, false
	}
	s, err := p.compile()
	if err != nil {
		return err, false
	}
	rows, err := send(sqlowner.Autocommit(), s.Context(ctx), s.SQLText, s.Bindings...)
	if err != nil {
		return err, false
	}
	err = callback.Isolated("decode autocommit write", func() error {
		return p.returning(ctx, nil, rows, scan)
	})
	if err != nil {
		return inspectOutcome(err, true)
	}
	return nil, false
}
func inspectOutcome(err error, autocommitted bool) (error, bool) {
	reconcile := true
	var outcome database.Outcome
	inspection := callback.Isolated("inspect orm write outcome", func() error {
		found, present, complete := errorgraph.As[*database.Error](err)
		if complete && present && found != nil {
			outcome = found.Outcome()
		}
		if !autocommitted {
			reconcile = !complete || present && (found == nil || outcome == database.Unknown || outcome == database.Committed)
		}
		return nil
	})
	if inspection != nil {
		err = safeerror.Join("operation failed", err, inspection)
		outcome = ""
	}
	if autocommitted {
		switch outcome {
		case database.NoCommit, database.RolledBack:
			return err, false
		case database.Unknown, database.Committed:
			return err, true
		}
		return safeerror.Retain(err, database.FoundryStatementUnknown(sqlowner.Outcomes(), "model write", err)), true
	}
	return err, reconcile
}

func writeContext(ctx context.Context, writer database.Transactor) error {
	if ctx == nil || writer == nil {
		return invalid("write requires a context and transactor")
	}
	return ctx.Err()
}

// Restore clears the deletion instant of one deleted key.
func Restore[M any, K comparable](ctx context.Context, tx database.Transactor, t Table[M, K], key K) (M, error) {
	return writeOne[M](ctx, tx, t.Query().Where(Eq(t.Key(), key)).state, querycore.RestoreModel, nil)
}

// ForceDeleteAll physically deletes matching rows within the selected scope. It runs no
// per-model hooks, observers or audit, and is refused under the same conditions as DeleteAll.
func ForceDeleteAll[M any](ctx context.Context, tx database.Transactor, q Query[M], soft SoftDeletable[M]) (int64, error) {
	if err := checkSoftDelete(soft.capability, q.state.table); err != nil {
		return 0, err
	}
	return writeAll[M](ctx, tx, q.state, querycore.ForceDeleteModel, nil)
}

func (p writePlan) mutated() bool {
	return len(p.query.table.mutators) > 0 && p.kind.SqlKind() != querycore.DeleteModel
}
func (p writePlan) mutate(ctx context.Context) (writePlan, error) {
	if !p.mutated() {
		return p, nil
	}
	if p.batch != nil {
		rows := make([][]querycore.MutationAssignment, len(p.batch))
		for i, row := range p.batch {
			var err error
			rows[i], err = querycore.MutateAssignments(ctx, row, p.query.table.mutators)
			if err != nil {
				return p, err
			}
		}
		p.batch = rows
		return p.mutateConflict(ctx)
	}
	var err error
	p.assignments, err = querycore.MutateAssignments(ctx, p.assignments, p.query.table.mutators)
	if err != nil {
		return p, err
	}
	return p.mutateConflict(ctx)
}

func writeFailure[R any](cause error, candidate R) error {
	return safeerror.Owned("model write requires transaction outcome reconciliation", &WriteError[R]{cause: cause, candidate: candidate})
}
