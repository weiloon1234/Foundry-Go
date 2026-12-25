package migrate

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxRollbackSteps bounds one explicit rollback.
const MaxRollbackSteps = 1000

// RollbackResult lists migrations whose reversal committed, in execution order.
// Interrupted names the attempted reversal lacking a successful confirmation;
// it may have committed when the returned database outcome is Unknown.
type RollbackResult struct {
	RolledBack  []Applied `json:"rolled_back"`
	Interrupted *Key      `json:"interrupted,omitempty"`
}

// RollbackPlan reports, without locking or changing anything, the last steps
// applied migrations that Rollback would reverse, in execution order. It returns an
// error naming the obstacle when that rollback would be refused.
func (p *Postgres) RollbackPlan(ctx context.Context, steps int) ([]Applied, error) {
	history, err := p.history(ctx, p.db)
	if err != nil {
		return nil, err
	}
	report, err := p.inspectProgress(ctx, p.db, history)
	if err != nil {
		return nil, err
	}
	return p.rollbackSelection(report, history, steps)
}

// Rollback selects the newest steps applied migrations and reverses dependents
// before prerequisites, taking the newest eligible migration first. Each runs
// its Down SQL and removes its history entry in its own transaction.
// It holds the migration lock and refuses before changing anything when
// history has drifted, when a nontransactional migration is unfinished (any
// checkpoint, also a StepReady one), when a selected migration belongs to a
// disabled feature or has no Down SQL, or when a migration outside the selection
// depends on one inside it. Earlier reversals stay committed if a later one
// fails. Rollback is an explicit operator action; it never runs during boot or
// migrate up.
func (p *Postgres) Rollback(ctx context.Context, steps int) (result RollbackResult, err error) {
	err = p.locked(ctx, func(session *database.Session) error {
		history, err := p.history(ctx, session)
		if err != nil {
			return err
		}
		report, err := p.inspectProgress(ctx, session, history)
		if err != nil {
			return err
		}
		selected, err := p.rollbackSelection(report, history, steps)
		if err != nil {
			return err
		}
		for _, applied := range selected {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := applied.Key
			result.Interrupted = &key
			item := p.registry.ordered[p.registry.byKey[key]]
			if statement, err := p.reverse(ctx, session, item); err != nil {
				_, err = p.failure(key, statement, "it was rolled back completely or not at all, so run migrate status before another rollback", err)
				return err
			}
			result.RolledBack = append(result.RolledBack, applied)
			result.Interrupted = nil
		}
		return nil
	})
	return result, err
}

// rollbackSelection picks the newest steps entries (batch, then registry
// order, descending) and validates the selection before ordering its reversals.
func (p *Postgres) rollbackSelection(report Report, history []Applied, steps int) ([]Applied, error) {
	if steps < 1 || steps > MaxRollbackSteps {
		return nil, safeerror.NewFault(fault.Invalid, fmt.Sprintf("rollback steps must be between 1 and %d", MaxRollbackSteps))
	}
	if err := report.Check(); err != nil {
		return nil, err
	}
	for _, status := range report.Statuses {
		if status.State == Incomplete || status.Progress != nil {
			// Check refused a checkpoint that needs reconciliation, so this one is
			// ready. Up finishes it, provided that its feature is enabled.
			way := "finish it with migrate up"
			if p.registry.ordered[p.registry.byKey[status.Key]].entry.Availability == FeatureDisabled {
				way = "enable its feature and " + way
			}
			return nil, safeerror.NewFault(fault.Conflict, "migration "+keyLabel(status.Key)+" is incomplete; "+way+" before rolling back")
		}
	}
	if steps > len(history) {
		return nil, safeerror.NewFault(fault.Invalid, fmt.Sprintf("rollback of %d step(s) exceeds the %d applied migration(s)", steps, len(history)))
	}
	ordered := slices.Clone(history)
	slices.SortStableFunc(ordered, func(a, b Applied) int {
		if a.Batch != b.Batch {
			return cmp.Compare(b.Batch, a.Batch)
		}
		return p.registry.byKey[b.Key] - p.registry.byKey[a.Key]
	})
	selected := ordered[:steps]
	chosen := make(map[Key]bool, steps)
	for _, applied := range selected {
		chosen[applied.Key] = true
		item := p.registry.ordered[p.registry.byKey[applied.Key]]
		if item.entry.Availability == FeatureDisabled {
			return nil, safeerror.NewFault(fault.Conflict, "migration "+keyLabel(applied.Key)+" belongs to a disabled feature; enable it before rollback")
		}
		if len(item.down) == 0 {
			return nil, safeerror.NewFault(fault.Invalid, "migration "+keyLabel(applied.Key)+" declares no Down SQL and cannot be rolled back")
		}
	}
	for _, applied := range ordered[steps:] {
		for _, required := range p.registry.ordered[p.registry.byKey[applied.Key]].entry.Requires {
			if chosen[required] {
				return nil, safeerror.NewFault(fault.Conflict, "migration "+keyLabel(applied.Key)+" depends on "+keyLabel(required)+", which the rollback would reverse")
			}
		}
	}
	return p.rollbackOrder(selected)
}

// The registry is acyclic. Count only dependents in the validated selection,
// then take the first eligible entry in newest-first order at each step.
func (p *Postgres) rollbackOrder(selected []Applied) ([]Applied, error) {
	dependents := make(map[Key]int, len(selected))
	for _, applied := range selected {
		dependents[applied.Key] = 0
	}
	for _, applied := range selected {
		for _, required := range p.registry.ordered[p.registry.byKey[applied.Key]].entry.Requires {
			if count, chosen := dependents[required]; chosen {
				dependents[required] = count + 1
			}
		}
	}
	ordered := make([]Applied, 0, len(selected))
	for len(ordered) < len(selected) {
		index := slices.IndexFunc(selected, func(applied Applied) bool {
			count, pending := dependents[applied.Key]
			return pending && count == 0
		})
		if index < 0 {
			return nil, safeerror.NewFault(fault.Cycle, "rollback selection contains a migration dependency cycle")
		}
		applied := selected[index]
		ordered = append(ordered, applied)
		delete(dependents, applied.Key)
		for _, required := range p.registry.ordered[p.registry.byKey[applied.Key]].entry.Requires {
			if count, pending := dependents[required]; pending {
				dependents[required] = count - 1
			}
		}
	}
	return ordered, nil
}

// reverse runs Down and removes the history entry atomically. With an error it
// returns the position of the statement that the database refused, or 0.
func (p *Postgres) reverse(ctx context.Context, session *database.Session, item migration) (refused int, err error) {
	err = session.Transaction(ctx, func(tx *database.Tx) error {
		for i, statement := range item.down {
			if _, err := tx.Exec(ctx, statement); err != nil {
				refused = i + 1
				return err
			}
		}
		removed, err := tx.Exec(ctx, "DELETE FROM "+p.table+" WHERE origin = $1 AND id = $2", string(item.entry.Key.Origin), string(item.entry.Key.ID))
		if err != nil {
			return err
		}
		if removed.RowsAffected != 1 {
			return safeerror.NewFault(fault.Conflict, "migration history changed during rollback")
		}
		return nil
	})
	return refused, err
}
