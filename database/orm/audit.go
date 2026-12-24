package orm

import (
	"context"
	"database/sql/driver"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"unsafe"

	auditrecord "github.com/weiloon1234/Foundry-Go/audit/record"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/sqlcallback"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/model"
)

// AuditRule retains the model owner of a field disclosure. Example: orm.AuditField(Orders.Note, record.Exclude).
type AuditRule[M any] struct {
	_          [0]*M
	field      *columnCore
	disclosure auditrecord.Disclosure
}

// AuditPolicy is an immutable model-owned disclosure policy; zero means Automatic for every field.
// Example: orm.AuditPolicyOf(Orders.Table, orm.AuditField(Orders.Note, record.Exclude)).
type AuditPolicy[M any] struct {
	_     [0]*M
	owner *tableCore
	rules map[*columnCore]auditrecord.Disclosure
	err   error
}

// AuditField selects disclosure for any declared stored column, including nullable, encrypted, and distinct-input columns.
// For encrypted columns, Automatic always redacts.
// Example: orm.AuditField(Orders.Note, record.Redact).
func AuditField[M, V, I, P any, K AnyColumnKind, R ColumnRole](field ColumnHandle[M, V, I, P, K, R], disclosure auditrecord.Disclosure) AuditRule[M] {
	return AuditRule[M]{field: columnCoreOf(field.stored), disclosure: disclosure}
}

// AuditPolicyOf snapshots field policies; duplicates, foreign fields, hidden primary keys and captured columns whose
// custom codec declares no WithParameterType fail registration or capture.
// Example: orm.AuditPolicyOf(Orders.Table, orm.AuditField(Orders.Note, record.Exclude)).
func AuditPolicyOf[M any, K comparable](table Table[M, K], rules ...AuditRule[M]) AuditPolicy[M] {
	p := AuditPolicy[M]{owner: table.core, rules: make(map[*columnCore]auditrecord.Disclosure), err: tableError(table.core)}
	for _, rule := range rules {
		if rule.field == nil || rule.field.owner != table.core {
			p.err = invalid("audit policy requires its declared model columns")
			continue
		}
		if _, exists := p.rules[rule.field]; exists {
			p.err = invalid("audit policy repeats a field")
		}
		if err := rule.disclosure.Validate(); err != nil {
			p.err = err
		}
		p.rules[rule.field] = rule.disclosure
	}
	if p.err == nil {
		p.err = validateAuditPolicy(table.core, p.owner, p.rules)
	}
	return p
}

func validateAuditPolicy(table, owner *tableCore, rules map[*columnCore]auditrecord.Disclosure) error {
	if err := tableError(table); err != nil {
		return err
	}
	if owner != nil && owner != table {
		return invalid("audit policy belongs to another declaration")
	}
	if rules[table.primary] != auditrecord.Automatic || auditrecord.SensitiveName(table.model.Primary) {
		return invalid("audit subject key must permit explicit identity capture")
	}
	// A captured value is recorded with its SQL representation. Refuse a column
	// without one here, before its first write rolls back.
	for _, column := range table.columns {
		if rule := rules[column]; rule == auditrecord.Exclude || rule == auditrecord.Ignore {
			continue
		}
		if column.kind < codec.TypeBoolean || column.kind > codec.TypeJSON {
			return invalid("audit column " + table.model.Table + "." + column.metadata.Name + " needs a codec with WithParameterType, or an Exclude or Ignore rule")
		}
	}
	return nil
}

// Audit captures an automatic operation's stored changes without getters, mutators or SQL.
// Example: history, err := Audit(Orders.Table, changes, AuditPolicy[Order]{}).
func Audit[M any, K comparable](table Table[M, K], changes Changes[M], policy AuditPolicy[M]) (auditrecord.Model[M, K], error) {
	var zero auditrecord.Model[M, K]
	if policy.err != nil {
		return zero, policy.err
	}
	if err := validateAuditPolicy(table.core, policy.owner, policy.rules); err != nil {
		return zero, err
	}
	state := changes.state
	if state == nil || state.table != table.core {
		return zero, invalid("audit requires changes from its table declaration")
	}
	operation, ok := state.operation.Get()
	if !ok {
		return zero, safeerror.NewFault(fault.Missing, "audit requires captured model changes")
	}
	snapshot := state.after
	if snapshot == nil {
		snapshot = state.before
	}
	if snapshot == nil {
		return zero, safeerror.NewFault(fault.Missing, "audit requires a stored model snapshot")
	}
	key := table.Key().stored
	if key == nil || key.core == nil {
		return zero, invalid("uninitialized table key")
	}
	stored := *(*K)(unsafe.Add(snapshot, key.core.offset))
	reference := model.NewReference[M](table.core.model.Table, stored, auditKeyCodec[K]{bind: key.bind, decode: key.decode})
	builder, err := auditrecord.NewBuilder(reference, operation, table.core.model.Primary, policy.rules[table.core.primary])
	if err != nil {
		return zero, err
	}
	err = captureAudit(state, policy.rules, func(field auditrecord.FoundryStoredField, disclosure auditrecord.Disclosure) error {
		return auditrecord.FoundryCapture(builder, field, disclosure, sqlowner.Metadata())
	})
	if err != nil {
		return zero, err
	}
	return builder.Build()
}

func captureAudit(state *changeState, rules map[*columnCore]auditrecord.Disclosure, capture func(auditrecord.FoundryStoredField, auditrecord.Disclosure) error) error {
	for _, field := range state.table.columns {
		flags := state.fields[field]
		stored := auditrecord.FoundryStoredField{Name: field.metadata.Name, Type: field.kind, Sensitive: field.sensitive || field.metadata.Encrypted,
			Before: state.before != nil, After: state.after != nil, Assigned: flags.assigned, Changed: flags.changed,
			Bind: func(after bool) (driver.Value, error) {
				snapshot := state.before
				if after {
					snapshot = state.after
				}
				return field.get(snapshot)
			}}
		if err := capture(stored, rules[field]); err != nil {
			return err
		}
	}
	return nil
}

// Auditing registers an instance-owned observer through audit.Register, inside the business transaction.
// Example: audit.Register(r, pool, recorderKey, config, Auditing(Orders.Table, policy)).
func Auditing[M any, K comparable](table Table[M, K], policy AuditPolicy[M]) auditrecord.Declaration {
	return auditrecord.Declare(func(r *foundation.Registrar, pool foundation.Key[*database.DB], resolve auditrecord.ResolveWriter) error {
		if policy.err != nil {
			return policy.err
		}
		if err := validateAuditPolicy(table.core, policy.owner, policy.rules); err != nil {
			return err
		}
		name, err := auditrecord.ObserverName[M]()
		if err != nil {
			return err
		}
		return RegisterObserver(r, pool, NewObserver[M](name), func(resolver foundation.Resolver) (func() Hooks[M], error) {
			writer, err := resolve(resolver)
			if err != nil {
				return nil, err
			}
			if writer == nil {
				return nil, invalid("audit writer is not initialized")
			}
			return func() Hooks[M] {
				write := func(ctx context.Context, tx *database.Tx, changes Changes[M]) error {
					captured, err := Audit(table, changes, policy)
					if err != nil {
						return err
					}
					if !shouldRecordAudit(changes.state, policy.rules) {
						return nil
					}
					return writer.RecordModel(ctx, tx, captured.Entry())
				}
				return Hooks[M]{Created: write, Updated: write, Deleted: write, Restored: write}
			}, nil
		})
	})
}

func shouldRecordAudit(state *changeState, rules map[*columnCore]auditrecord.Disclosure) bool {
	if operation, _ := state.operation.Get(); operation != lifecycle.Update {
		return true
	}
	ignored := false
	for field, flags := range state.fields {
		if !flags.assigned && !flags.changed {
			continue
		}
		if timestamps := state.table.model.Timestamps; timestamps != nil && field.metadata.Name == timestamps.Updated {
			continue
		}
		if rules[field] == auditrecord.Ignore {
			ignored = true
			continue
		}
		return true
	}
	return !ignored
}

// Identity uses the declaration's existing codec functions without rebuilding a representation adapter.
type auditKeyCodec[K any] struct {
	bind   func(K) (driver.Value, error)
	decode func(any) (K, error)
}

// Bind delegates key encoding to the retained declaration binder.
func (c auditKeyCodec[K]) Bind(v K) (driver.Value, error) { return c.bind(v) }

// Decode delegates key decoding to the retained declaration decoder.
func (c auditKeyCodec[K]) Decode(v any) (K, error) { return c.decode(v) }

// ContainsCallbacks reports that both functions are those of a database codec,
// which contains the code of an application itself.
func (auditKeyCodec[K]) ContainsCallbacks(sqlcallback.Contained) {}
