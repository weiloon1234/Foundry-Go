package migrate

import (
	"context"
	"math"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// StepState identifies a nontransactional migration statement's durable checkpoint state.
type StepState string

const (
	// StepReady means no statement is in flight: the next Up continues with the first unconfirmed statement,
	// unless the migration's feature is disabled.
	StepReady StepState = "ready"
	// StepInFlight is recorded before a statement runs. If it remains, the statement is still running or its result
	// was never recorded; Up refuses it until Reconcile.
	StepInFlight StepState = "in_flight"
	// StepUncertain is recorded when a statement returned an error, so its effect is unknown; Up refuses it until
	// Reconcile. If it cannot be recorded, for example after cancellation, the checkpoint stays StepInFlight.
	StepUncertain StepState = "uncertain"
)

// Progress is a durable nontransactional checkpoint. Confirmed counts statements
// with a successfully recorded result. InFlight/Uncertain never authorize retry.
// Revision protects reconciliation against a stale inspection snapshot.
type Progress struct {
	// Key is the origin and ID of the unfinished migration.
	Key Key `json:"key"`
	// Version is the Definition.Version the migration started with; resuming requires the same value.
	Version Version `json:"version"`
	// Checksum is the definition checksum the migration started with; resuming requires the same value.
	Checksum Checksum `json:"checksum"`
	// Batch is assigned when the migration starts; a resumed run keeps it and writes it to the history row.
	Batch int64 `json:"batch"`
	// Confirmed counts the leading statements recorded as done, so SQL[Confirmed] is the next one to run or to
	// reconcile. It equals len(SQL) when only the history row is left to write.
	Confirmed int `json:"confirmed_statements"`
	// State says whether the next statement is ready to run or needs Reconcile.
	State StepState `json:"state"`
	// Revision starts at 1 and grows with each checkpoint change; Reconcile refuses a Progress that differs from
	// the stored one.
	Revision int64 `json:"revision"`
	// UpdatedAt is the database time, in UTC, of the last checkpoint change.
	UpdatedAt time.Time `json:"updated_at"`
}

// StatementOutcome is an operator's explicit attestation after inspecting actual
// database state. Foundry does not infer whether an interrupted statement ran.
type StatementOutcome string

const (
	// StatementApplied attests that the statement took full effect: it is counted as confirmed and the next Up
	// that runs the migration continues after it.
	StatementApplied StatementOutcome = "applied"
	// StatementNotApplied attests that the statement had no effect, so the next Up that runs the migration
	// runs it again. Repair any partial effect first.
	StatementNotApplied StatementOutcome = "not_applied"
)

// ErrReconciliationRequired matches, with errors.Is, the Up error for a nontransactional migration interrupted
// during that run; read Status, and Reconcile only a checkpoint that is not StepReady. A later Up that finds
// such a checkpoint fails with fault.Conflict instead.
var ErrReconciliationRequired = safeerror.New("nontransactional migration requires reconciliation")

// InterruptedMigration retains the checkpoint and cause of an interrupted nontransactional migration.
// Inspect database state before reconciling an uncertain statement.
type InterruptedMigration struct {
	Progress Progress
	cause    error
}

// Error returns a fixed reconciliation message without formatting the cause.
func (*InterruptedMigration) Error() string {
	return "nontransactional migration interrupted; inspect progress and database state before resuming"
}

// Unwrap returns the retained interruption cause.
func (e *InterruptedMigration) Unwrap() error { return e.cause }

// Is reports whether target is ErrReconciliationRequired.
func (*InterruptedMigration) Is(target error) bool { return target == ErrReconciliationRequired }

func (p *Postgres) ensureProgress(ctx context.Context, session *database.Session) error {
	needed := false
	for _, item := range p.registry.ordered {
		needed = needed || item.entry.Mode == NonTransactional
	}
	if !needed {
		return nil
	}
	_, err := session.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+p.progressTable+` (
origin text NOT NULL, id text NOT NULL, version text NOT NULL,
checksum text NOT NULL CHECK (checksum ~ '^[0-9a-f]{64}$'),
batch bigint NOT NULL CHECK (batch > 0),
confirmed integer NOT NULL CHECK (confirmed >= 0),
state text NOT NULL CHECK (state IN ('ready','in_flight','uncertain')),
revision bigint NOT NULL CHECK (revision > 0),
updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
PRIMARY KEY(origin,id))`)
	return err
}
func (p *Postgres) progress(ctx context.Context, executor database.Executor) ([]Progress, error) {
	var kind string
	err := database.ScanOne(ctx, executor, `SELECT c.relkind::text FROM pg_catalog.pg_class AS c JOIN pg_catalog.pg_namespace AS n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname=$2`, []any{p.config.Schema, p.progressName}, &kind)
	if missingRelation(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind != "r" {
		return nil, safeerror.NewFault(fault.Invalid, "migration progress relation must be an ordinary table")
	}
	var records []Progress
	err = database.ForEach(ctx, executor, "SELECT origin,id,version,checksum,batch,confirmed,state,revision,updated_at FROM "+p.progressTable+" ORDER BY origin,id LIMIT $1", []any{p.config.MaxHistory + 1}, func(row database.Row) (Progress, error) {
		var item Progress
		var checksum string
		if err := row.Scan(&item.Key.Origin, &item.Key.ID, &item.Version, &checksum, &item.Batch, &item.Confirmed, &item.State, &item.Revision, &item.UpdatedAt); err != nil {
			return item, err
		}
		parsed, err := ParseChecksum(checksum)
		if err != nil {
			return item, err
		}
		item.Checksum = parsed
		item.UpdatedAt = item.UpdatedAt.UTC()
		if !validKey(item.Key) || !validName(string(item.Version)) || item.Batch < 1 || item.Confirmed < 0 || item.Revision < 1 || item.UpdatedAt.IsZero() || item.State != StepReady && item.State != StepInFlight && item.State != StepUncertain {
			return item, safeerror.NewFault(fault.Invalid, "invalid migration progress record")
		}
		return item, nil
	}, func(item Progress) error {
		if len(records) >= p.config.MaxHistory {
			return safeerror.NewFault(fault.Invalid, "migration progress exceeds configured limit")
		}
		records = append(records, item)
		return nil
	})
	return records, err
}
func (p *Postgres) inspectProgress(ctx context.Context, executor database.Executor, history []Applied) (Report, error) {
	report, err := p.registry.Inspect(history)
	if err != nil {
		return Report{}, err
	}
	records, err := p.progress(ctx, executor)
	if err != nil {
		return Report{}, err
	}
	for _, record := range records {
		index := -1
		for i := range report.Statuses {
			if report.Statuses[i].Key == record.Key {
				index = i
				break
			}
		}
		if index < 0 {
			report.Statuses = append(report.Statuses, Status{Key: record.Key, State: Missing, Progress: &record})
			report.Problems = append(report.Problems, Problem{Code: DefinitionMissing, Key: record.Key})
			continue
		}
		status := &report.Statuses[index]
		status.Progress = &record
		item, exists := p.registry.byKey[record.Key]
		if !exists || status.Applied != nil || !matchesProgress(record, p.registry.ordered[item]) {
			status.State = Changed
			report.Problems = append(report.Problems, Problem{Code: ProgressMismatch, Key: record.Key})
			continue
		}
		status.State = Incomplete
		report.LastBatch = max(report.LastBatch, record.Batch)
		if record.State != StepReady {
			report.Problems = append(report.Problems, Problem{Code: ReconciliationRequired, Key: record.Key})
		}
	}
	p.inspectProgressDependencies(&report)
	return report, nil
}

// An unfinished migration proves its prerequisites were completed before its
// first statement. Missing prerequisite history is drift, not permission to
// rerun an earlier migration or reconcile against an inconsistent history.
func (p *Postgres) inspectProgressDependencies(report *Report) {
	for _, status := range report.Statuses {
		if status.Progress == nil || status.Definition == nil || status.Applied != nil {
			continue
		}
		for _, dependency := range status.Definition.Requires {
			index, exists := p.registry.byKey[dependency]
			if !exists || report.Statuses[index].Applied == nil {
				report.Problems = append(report.Problems, Problem{Code: DependencyNotApplied, Key: status.Key, Dependency: &dependency})
			}
		}
	}
}
func matchesProgress(record Progress, item migration) bool {
	return item.entry.Mode == NonTransactional && record.Version == item.entry.Version && record.Checksum == item.entry.Checksum && record.Confirmed <= len(item.statements) && (record.State == StepReady || record.Confirmed < len(item.statements))
}
func (p *Postgres) moveProgress(ctx context.Context, session *database.Session, current Progress, state StepState, confirmed int) (Progress, error) {
	if current.Revision == math.MaxInt64 {
		return current, safeerror.NewFault(fault.Invalid, "migration progress revision is exhausted")
	}
	updated := current
	updated.State = state
	updated.Confirmed = confirmed
	updated.Revision++
	err := database.ScanOne(ctx, session, "UPDATE "+p.progressTable+" SET state=$1,confirmed=$2,revision=revision+1,updated_at=CURRENT_TIMESTAMP WHERE origin=$3 AND id=$4 AND version=$5 AND checksum=$6 AND revision=$7 AND state=$8 RETURNING updated_at", []any{string(state), confirmed, string(current.Key.Origin), string(current.Key.ID), string(current.Version), current.Checksum.String(), current.Revision, string(current.State)}, &updated.UpdatedAt)
	if err != nil {
		return current, err
	}
	updated.UpdatedAt = updated.UpdatedAt.UTC()
	return updated, nil
}
func (p *Postgres) applyNonTransactional(ctx context.Context, session *database.Session, item migration, batch int64) (Applied, int, error) {
	records, err := p.progress(ctx, session)
	if err != nil {
		return Applied{}, 0, err
	}
	current := Progress{Key: item.entry.Key, Version: item.entry.Version, Checksum: item.entry.Checksum, Batch: batch, State: StepReady, Revision: 1}
	exists := false
	for _, record := range records {
		if record.Key == current.Key {
			current = record
			exists = true
			break
		}
	}
	if !exists {
		err = database.ScanOne(ctx, session, "INSERT INTO "+p.progressTable+" (origin,id,version,checksum,batch,confirmed,state,revision) VALUES($1,$2,$3,$4,$5,0,'ready',1) RETURNING updated_at", []any{string(current.Key.Origin), string(current.Key.ID), string(current.Version), current.Checksum.String(), batch}, &current.UpdatedAt)
		if err != nil {
			return Applied{}, 0, err
		}
	}
	if !matchesProgress(current, item) || current.State != StepReady {
		return Applied{}, 0, safeerror.Owned("nontransactional migration interrupted; inspect progress and database state before resuming", &InterruptedMigration{Progress: current, cause: ErrReconciliationRequired})
	}
	for current.Confirmed < len(item.statements) {
		running, err := p.moveProgress(ctx, session, current, StepInFlight, current.Confirmed)
		if err != nil {
			return Applied{}, 0, safeerror.Owned("nontransactional migration interrupted; inspect progress and database state before resuming", &InterruptedMigration{Progress: current, cause: err})
		}
		current = running
		if _, err = session.Exec(ctx, item.statements[current.Confirmed]); err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.config.CleanupTimeout)
			failed, markErr := p.moveProgress(cleanup, session, current, StepUncertain, current.Confirmed)
			cancel()
			if markErr == nil {
				current = failed
			}
			return Applied{}, current.Confirmed + 1, safeerror.Owned("nontransactional migration interrupted; inspect progress and database state before resuming", &InterruptedMigration{Progress: current, cause: safeerror.Join("operation failed", err, markErr)})
		}
		confirmed, err := p.moveProgress(ctx, session, current, StepReady, current.Confirmed+1)
		if err != nil {
			return Applied{}, 0, safeerror.Owned("nontransactional migration interrupted; inspect progress and database state before resuming", &InterruptedMigration{Progress: current, cause: err})
		}
		current = confirmed
	}
	applied := Applied{Key: current.Key, Version: current.Version, Checksum: current.Checksum, Batch: current.Batch}
	// Only final bookkeeping is transactional; preceding SQL is already durable.
	err = session.Transaction(ctx, func(tx *database.Tx) error {
		if err := database.ScanOne(ctx, tx, "INSERT INTO "+p.table+" (origin,id,version,checksum,batch) VALUES($1,$2,$3,$4,$5) RETURNING applied_at", []any{string(applied.Key.Origin), string(applied.Key.ID), string(applied.Version), applied.Checksum.String(), applied.Batch}, &applied.AppliedAt); err != nil {
			return err
		}
		result, err := tx.Exec(ctx, "DELETE FROM "+p.progressTable+" WHERE origin=$1 AND id=$2 AND revision=$3", string(current.Key.Origin), string(current.Key.ID), current.Revision)
		if err != nil {
			return err
		}
		if result.RowsAffected != 1 {
			return safeerror.NewFault(fault.Conflict, "migration progress changed during finalization")
		}
		return nil
	})
	if err != nil {
		return Applied{}, 0, safeerror.Owned("nontransactional migration interrupted; inspect progress and database state before resuming", &InterruptedMigration{Progress: current, cause: err})
	}
	applied.AppliedAt = applied.AppliedAt.UTC()
	return applied, 0, nil
}

// Reconcile records an operator-verified outcome for exactly the inspected
// uncertain statement under the runner's advisory lock. It executes no migration
// SQL. Inspect the catalog/data first; a wrong attestation can lose/repeat effects.
// Up then resumes from the resulting checkpoint, unless the migration's
// feature is disabled. Stale snapshots fail closed.
func (p *Postgres) Reconcile(ctx context.Context, expected Progress, outcome StatementOutcome) (Progress, error) {
	if outcome != StatementApplied && outcome != StatementNotApplied {
		return Progress{}, safeerror.NewFault(fault.Invalid, "invalid migration reconciliation outcome")
	}
	var result Progress
	err := p.locked(ctx, func(session *database.Session) error {
		records, err := p.progress(ctx, session)
		if err != nil {
			return err
		}
		for _, current := range records {
			if current.Key != expected.Key {
				continue
			}
			if current != expected || current.State == StepReady {
				return safeerror.NewFault(fault.Conflict, "migration reconciliation snapshot is stale")
			}
			index, exists := p.registry.byKey[current.Key]
			if !exists || !matchesProgress(current, p.registry.ordered[index]) {
				return safeerror.NewFault(fault.Conflict, "migration definition does not match interrupted progress")
			}
			history, err := p.history(ctx, session)
			if err != nil {
				return err
			}
			report, err := p.registry.Inspect(history)
			if err != nil {
				return err
			}
			report.Statuses[index].Progress = &current
			p.inspectProgressDependencies(&report)
			if err := report.Check(); err != nil {
				return err
			}
			for _, entry := range history {
				if entry.Key == current.Key {
					return safeerror.NewFault(fault.Conflict, "migration already has completion history")
				}
			}
			confirmed := current.Confirmed
			if outcome == StatementApplied {
				confirmed++
			}
			result, err = p.moveProgress(ctx, session, current, StepReady, confirmed)
			return err
		}
		return safeerror.NewFault(fault.Missing, "migration progress no longer exists")
	})
	return result, err
}
