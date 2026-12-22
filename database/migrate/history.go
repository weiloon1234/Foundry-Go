package migrate

import (
	"fmt"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Applied records a completed migration. Nontransactional statements finish
// before their history entry; their effects are not atomic with history.
type Applied struct {
	// Key is the origin and ID that the history row is stored under; two rows cannot share one.
	Key Key `json:"key"`
	// Version is the Definition.Version recorded when the migration ran; a different registered value is reported
	// as Changed.
	Version Version `json:"version"`
	// Checksum is the definition checksum recorded when the migration ran; a registered definition that hashes
	// differently is reported as Changed.
	Checksum Checksum `json:"checksum"`
	// Batch groups migrations by the Up run that started them, counting from 1. Rollback takes higher batches first.
	Batch int64 `json:"batch"`
	// AppliedAt is the database's timestamp, in UTC, of the transaction that wrote the history row. For a
	// transactional migration that is when it began, not when it finished.
	AppliedAt time.Time `json:"applied_at"`
}

// State is a migration's status relative to the currently registered definitions.
type State string

const (
	// Pending is an available migration with no history row and no checkpoint; Up runs it.
	Pending State = "pending"
	// PendingDisabled is the state of an unapplied FeatureDisabled definition, which status lists apart from the other migrations.
	PendingDisabled State = "pending_feature_disabled"
	// Incomplete is a nontransactional migration with a matching checkpoint and no history row. A Postgres runner
	// reports it; Registry.Inspect, which sees history only, does not.
	Incomplete State = "incomplete"
	// Complete is a migration whose history row matches the registered version and checksum; its value is "applied".
	Complete State = "applied"
	// Changed is a migration whose history row or checkpoint does not fit the registered definition; Up refuses
	// while one exists.
	Changed State = "changed"
	// Missing is a history row or checkpoint whose key has no registered definition; Up refuses while one exists.
	Missing State = "missing_definition"
)

// Status contains current metadata and, when present, its recorded history.
type Status struct {
	Progress   *Progress `json:"progress,omitempty"`
	Key        Key       `json:"key"`
	State      State     `json:"state"`
	Definition *Entry    `json:"definition,omitempty"`
	Applied    *Applied  `json:"applied,omitempty"`
}

// ProblemCode names a specific history conflict that prevents an up operation.
type ProblemCode string

const (
	// ReconciliationRequired reports a checkpoint in StepInFlight or StepUncertain: inspect the database, then call
	// Postgres.Reconcile. Status takes no lock, so a statement that another process is still running is reported too.
	ReconciliationRequired ProblemCode = "reconciliation_required"
	// ProgressMismatch reports a checkpoint that does not fit: the registered version, checksum or mode differs from
	// the one that started it, or the migration also has a history row.
	ProgressMismatch ProblemCode = "progress_mismatch"
	// DefinitionChanged reports an applied migration whose registered version or checksum differs from its history row.
	DefinitionChanged ProblemCode = "definition_changed"
	// DefinitionMissing reports a history row or checkpoint for a migration that is not registered.
	DefinitionMissing ProblemCode = "definition_missing"
	// DependencyNotApplied reports an applied or partly applied migration whose prerequisite, in Problem.Dependency,
	// has no history row.
	DependencyNotApplied ProblemCode = "dependency_not_applied"
	// DependencyDisabled reports a pending migration that requires an unapplied migration of a disabled feature, in
	// Problem.Dependency. Enable that feature to proceed.
	DependencyDisabled ProblemCode = "dependency_feature_disabled"
)

// Problem identifies history drift without including migration SQL or values.
type Problem struct {
	Code       ProblemCode `json:"code"`
	Key        Key         `json:"key"`
	Dependency *Key        `json:"dependency,omitempty"`
}

// Report is a caller-owned status snapshot. Problems may be shown by read-only
// status commands; Check must succeed before applying any pending definitions.
type Report struct {
	Statuses  []Status  `json:"migrations"`
	Problems  []Problem `json:"problems,omitempty"`
	LastBatch int64     `json:"last_batch"`
}

// StatusReport is the console wire contract. Unrun disabled definitions are
// separate so older deploy tools continue to recognize every healthy history row.
// Conflicting or incomplete history remains in Migrations and Problems.
type StatusReport struct {
	Migrations      []Status  `json:"migrations"`
	DisabledPending []Status  `json:"disabled_pending,omitempty"`
	Problems        []Problem `json:"problems,omitempty"`
	LastBatch       int64     `json:"last_batch"`
}

// StatusReport projects the complete inspection snapshot for status output.
func (r Report) StatusReport() StatusReport {
	result := StatusReport{Migrations: make([]Status, 0, len(r.Statuses)), Problems: r.Problems, LastBatch: r.LastBatch}
	for _, status := range r.Statuses {
		if status.State == PendingDisabled {
			result.DisabledPending = append(result.DisabledPending, status)
		} else {
			result.Migrations = append(result.Migrations, status)
		}
	}
	return result
}

// Check reports drift without formatting untrusted SQL or stored values.
func (r Report) Check() error {
	if len(r.Problems) != 0 {
		return safeerror.NewFault(fault.Conflict, fmt.Sprintf("migration history has %d conflict(s); inspect status before applying changes", len(r.Problems)))
	}
	return nil
}

// Inspect validates a history snapshot and reports missing/changed definitions
// and dependencies. It performs no database I/O and does not repair history.
func (r *Registry) Inspect(history []Applied) (Report, error) {
	report := Report{Statuses: make([]Status, 0, len(r.ordered))}
	byKey := make(map[Key]Applied, len(history))
	for _, entry := range history {
		if !validKey(entry.Key) || !validName(string(entry.Version)) || entry.Batch <= 0 || entry.AppliedAt.IsZero() {
			return Report{}, safeerror.NewFault(fault.Invalid, "invalid migration history record")
		}
		if _, exists := byKey[entry.Key]; exists {
			return Report{}, safeerror.NewFault(fault.Duplicate, "duplicate migration history record")
		}
		entry.AppliedAt = entry.AppliedAt.UTC()
		byKey[entry.Key] = entry
		report.LastBatch = max(report.LastBatch, entry.Batch)
	}
	for _, item := range r.ordered {
		entry := copyEntry(item.entry)
		status := Status{Key: entry.Key, State: Pending, Definition: &entry}
		if entry.Availability == FeatureDisabled {
			status.State = PendingDisabled
		}
		if applied, exists := byKey[entry.Key]; exists {
			status.State = Complete
			status.Applied = &applied
			if applied.Checksum != entry.Checksum || applied.Version != entry.Version {
				status.State = Changed
				report.Problems = append(report.Problems, Problem{Code: DefinitionChanged, Key: entry.Key})
			}
			for _, key := range entry.Requires {
				if _, exists := byKey[key]; !exists {
					dependency := key
					report.Problems = append(report.Problems, Problem{Code: DependencyNotApplied, Key: entry.Key, Dependency: &dependency})
				}
			}
		}
		if status.State == Pending {
			for _, key := range entry.Requires {
				if _, applied := byKey[key]; !applied && r.ordered[r.byKey[key]].entry.Availability == FeatureDisabled {
					dependency := key
					report.Problems = append(report.Problems, Problem{Code: DependencyDisabled, Key: entry.Key, Dependency: &dependency})
				}
			}
		}
		report.Statuses = append(report.Statuses, status)
	}
	var missing []Key
	for key := range byKey {
		if _, exists := r.byKey[key]; !exists {
			missing = append(missing, key)
		}
	}
	sortKeys(missing)
	for _, key := range missing {
		applied := byKey[key]
		report.Statuses = append(report.Statuses, Status{Key: key, State: Missing, Applied: &applied})
		report.Problems = append(report.Problems, Problem{Code: DefinitionMissing, Key: key})
	}
	return report, nil
}

// Pending returns execution metadata only if the entire history is consistent.
// It is a snapshot, not a lock or authorization to execute an old plan; a runner
// must inspect history again while holding its database migration lock.
func (r *Registry) Pending(history []Applied) ([]Entry, error) {
	report, err := r.Inspect(history)
	if err != nil {
		return nil, err
	}
	if err := report.Check(); err != nil {
		return nil, err
	}
	var pending []Entry
	for _, status := range report.Statuses {
		if status.State == Pending {
			pending = append(pending, copyEntry(*status.Definition))
		}
	}
	return pending, nil
}
