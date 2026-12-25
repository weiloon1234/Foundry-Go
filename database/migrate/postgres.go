package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/sqlstate"
)

// PostgresConfig owns a migration history namespace and resource bounds. The
// schema/table must be simple PostgreSQL identifiers of at most 63 ASCII bytes.
// All cooperating runners must use the same history schema and table.
//
// LockTimeout bounds acquisition of the runner's advisory lock. Up, Rollback and
// Reconcile also set PostgreSQL's lock_timeout to StatementLockTimeout for their
// session, so DDL that cannot obtain a table lock fails instead of queueing
// behind long transactions and blocking application traffic; a transactional
// migration then rolls back and can be retried. StatementTimeout sets
// statement_timeout for the session; zero disables it, so long migrations are not
// canceled by an application pool limit. SearchPath, when set, makes that one
// schema (then pg_temp) the session search_path, so unqualified migration SQL
// creates and alters objects in it; empty keeps the connection's own path. All
// settings are restored before the connection returns to the pool. History and
// progress tables are always schema-qualified.
type PostgresConfig struct {
	// Schema holds the history and progress tables; an Up with pending work creates it when missing.
	// DefaultPostgresConfig uses foundry_ops.
	Schema string
	// Table is the history table name, schema_migrations by default. With Schema it also derives the progress table
	// name and the advisory lock.
	Table string
	// LockTimeout is how long Up, Rollback and Reconcile wait for the runner's advisory lock before failing with
	// fault.Timeout. It must be positive; the default is 30 seconds.
	LockTimeout time.Duration
	// LockPollInterval is the pause between attempts to take the advisory lock; positive, 50 milliseconds by default.
	LockPollInterval time.Duration
	// CleanupTimeout bounds each cleanup step: marking a failed statement uncertain, resetting session settings and
	// releasing the lock. After ctx is canceled these fail and the connection is discarded. Positive; default 5s.
	CleanupTimeout time.Duration
	// MaxHistory is the most history rows, and progress rows, a runner reads; more fails with fault.Invalid, as does
	// an Up that would pass it. It must be positive; the default is 10000.
	MaxHistory int
	// StatementLockTimeout is the session's lock_timeout during Up, Rollback and Reconcile, in whole milliseconds.
	// Zero disables it; DefaultPostgresConfig sets 10 seconds.
	StatementLockTimeout time.Duration
	// StatementTimeout is the session's statement_timeout during Up, Rollback and Reconcile, in whole milliseconds.
	// Zero, the default, disables it.
	StatementTimeout time.Duration
	// SearchPath is a schema made the session search_path (then pg_temp) for unqualified migration SQL; empty keeps
	// the connection's own path.
	SearchPath string
}

// DefaultPostgresConfig returns the foundry_ops.schema_migrations namespace and default runner limits.
// Statement timeout is disabled and the connection's search path is retained.
func DefaultPostgresConfig() PostgresConfig {
	return PostgresConfig{Schema: "foundry_ops", Table: "schema_migrations", LockTimeout: 30 * time.Second, LockPollInterval: 50 * time.Millisecond, CleanupTimeout: 5 * time.Second, MaxHistory: 10000, StatementLockTimeout: 10 * time.Second}
}

// Validate checks identifiers and runner limits, returning fault.Invalid for unsupported settings.
func (c PostgresConfig) Validate() error {
	if !sqlname.Valid(c.Schema) || !sqlname.Valid(c.Table) || len(c.Schema) > 63 || len(c.Table) > 63 || c.LockTimeout <= 0 || c.LockPollInterval <= 0 || c.CleanupTimeout <= 0 || c.MaxHistory <= 0 || c.MaxHistory == math.MaxInt || !sessionLimit(c.StatementLockTimeout) || !sessionLimit(c.StatementTimeout) || (c.SearchPath != "" && !sqlname.Valid(c.SearchPath)) {
		return safeerror.NewFault(fault.Invalid, "invalid PostgreSQL migration configuration")
	}
	return nil
}

// sessionLimit accepts PostgreSQL's whole-millisecond integer timeout range.
func sessionLimit(limit time.Duration) bool {
	return limit >= 0 && limit%time.Millisecond == 0 && limit <= time.Duration(math.MaxInt32)*time.Millisecond
}

// Postgres is an explicit PostgreSQL migration runner over Foundry's DB. Creating
// it performs no I/O. Status never creates a history table; only Up and Rollback
// run migration SQL. There is no reset, wipe, or automatic synchronization.
type Postgres struct {
	db            *database.DB
	registry      *Registry
	config        PostgresConfig
	table         string
	progressTable string
	progressName  string
	lockKey       int64
}

// NewPostgres binds an immutable registry and the intended history namespace.
// The supplied DB must connect to PostgreSQL; protocol fixtures do not certify a
// different database's compatibility with PostgreSQL SQL and advisory locks.
func NewPostgres(db *database.DB, registry *Registry, config PostgresConfig) (*Postgres, error) {
	if db == nil || registry == nil {
		return nil, safeerror.NewFault(fault.Invalid, "migration runner needs a database and registry")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	qualified := `"` + config.Schema + `"."` + config.Table + `"`
	// NUL cannot occur in validated identifiers, so components cannot collide.
	hash := sha256.Sum256([]byte("foundry-go:migrations:v1\x00" + config.Schema + "\x00" + config.Table))
	progressName := config.Table[:min(len(config.Table), 37)] + "_progress_" + fmt.Sprintf("%x", hash[:8])
	return &Postgres{db: db, registry: registry, config: config, table: qualified, progressName: progressName, progressTable: `"` + config.Schema + `"."` + progressName + `"`, lockKey: int64(binary.BigEndian.Uint64(hash[:8]))}, nil
}

// Registry returns the immutable registry this runner applies.
func (p *Postgres) Registry() *Registry { return p.registry }

// Status reads committed history and progress in one read-only snapshot and
// reports definition drift. Missing tables require no schema changes or advisory lock.
func (p *Postgres) Status(ctx context.Context) (Report, error) {
	var report Report
	err := p.db.Transaction(ctx, func(tx *database.Tx) error {
		history, err := p.history(ctx, tx)
		if err != nil {
			return err
		}
		report, err = p.inspectProgress(ctx, tx, history)
		return err
	}, database.TxOptions{ReadOnly: true, Isolation: database.RepeatableRead})
	if err != nil {
		return Report{}, err
	}
	return report, nil
}

// RunResult preserves migrations known to have committed before a later failure.
// Batch is the batch for fresh migrations, or the earliest resumed batch if
// every pending migration has a checkpoint. Applied records each actual batch.
// Interrupted names the attempted migration lacking a successful confirmation;
// it may have committed when the returned database outcome is Unknown.
// Failure is the database's reason for Interrupted. It is nil when the failure
// did not come from the database.
type RunResult struct {
	Batch       int64     `json:"batch"`
	Applied     []Applied `json:"applied"`
	Interrupted *Key      `json:"interrupted,omitempty"`
	Failure     *Failure  `json:"failure,omitempty"`
}

// Failure says where and why the database refused a migration. It holds
// positions and published constants that are safe to print, never SQL, values or
// the server's message, which PostgreSQL keeps in its own log.
type Failure struct {
	// Statement is the position of the refused statement in Definition.SQL, counted from 1. It is 0 when the failure
	// was not the refusal of one of them, for example at commit or while the runner recorded its progress.
	Statement int `json:"statement,omitempty"`
	// Code is Foundry's classification, such as database.QueryFailed. It is empty for a code that is not one of
	// Foundry's own.
	Code database.Code `json:"code,omitempty"`
	// SQLState is PostgreSQL's error code, such as "42P07". It is empty when the server sent none, and for a code
	// outside PostgreSQL's published list, which a function or a trigger can raise.
	SQLState string `json:"sqlstate,omitempty"`
	// Condition is PostgreSQL's name for SQLState, such as "duplicate_table".
	Condition string `json:"condition,omitempty"`
}

func describeFailure(classified *database.Error, statement int) *Failure {
	failure := &Failure{Statement: statement, Condition: sqlstate.Condition(classified.SQLState())}
	if failure.Condition != "" {
		failure.SQLState = classified.SQLState()
	}
	for _, attribute := range errordiag.Describe(classified).Attributes {
		if attribute.Key == "database_code" {
			failure.Code = database.Code(attribute.Value)
		}
	}
	return failure
}

// text lists what is known, such as "query_failed, SQLSTATE 42P07 duplicate_table, statement 2".
func (f *Failure) text() string {
	facts := []string{"database failure"}
	if f.Code != "" {
		facts[0] = string(f.Code)
	}
	if f.SQLState != "" {
		facts = append(facts, "SQLSTATE "+f.SQLState+" "+f.Condition)
	}
	if f.Statement != 0 {
		facts = append(facts, "statement "+strconv.Itoa(f.Statement))
	}
	return strings.Join(facts, ", ")
}

// Up holds one session advisory lock across history validation and all pending
// migrations. Transactional definitions and history commit atomically; explicitly
// nontransactional statements use a durable progress journal. An uncertain step
// blocks further execution until explicit reconciliation. In both modes,
// earlier successful migrations remain committed if a later migration fails.
// A new call inspects history again under the lock. No callback is blindly retried.
func (p *Postgres) Up(ctx context.Context) (result RunResult, err error) {
	err = p.locked(ctx, func(session *database.Session) error {
		history, err := p.history(ctx, session)
		if err != nil {
			return err
		}
		report, err := p.inspectProgress(ctx, session, history)
		if err != nil {
			return err
		}
		if err := report.Check(); err != nil {
			return err
		}
		var pending []Status
		var resumedBatch int64
		fresh := false
		for _, status := range report.Statuses {
			if (status.State == Pending || status.State == Incomplete) && status.Definition.Availability == Available {
				pending = append(pending, status)
				if status.Progress == nil {
					fresh = true
				} else if resumedBatch == 0 || status.Progress.Batch < resumedBatch {
					resumedBatch = status.Progress.Batch
				}
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if len(pending) > p.config.MaxHistory-len(history) {
			return safeerror.NewFault(fault.Invalid, "pending migrations would exceed configured history limit")
		}
		if fresh && report.LastBatch == math.MaxInt64 {
			return safeerror.NewFault(fault.Invalid, "migration batch number is exhausted")
		}
		if err := p.ensureHistory(ctx, session); err != nil {
			return err
		}
		if err := p.ensureProgress(ctx, session); err != nil {
			return err
		}
		result.Batch = resumedBatch
		if fresh {
			result.Batch = report.LastBatch + 1
		}
		for _, status := range pending {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := status.Key
			result.Interrupted = &key
			batch := result.Batch
			if status.Progress != nil {
				batch = status.Progress.Batch
			}
			applied, statement, err := p.apply(ctx, session, p.registry.ordered[p.registry.byKey[key]], batch)
			if err != nil {
				result.Failure, err = p.failure(key, statement, "it was applied completely or not at all, so run migrate up again, which reads the history first", err)
				return err
			}
			result.Applied = append(result.Applied, applied)
			result.Interrupted = nil
		}
		return nil
	})
	return result, err
}

func (p *Postgres) locked(ctx context.Context, run func(*database.Session) error) error {
	return p.db.Session(ctx, func(session *database.Session) (err error) {
		if err := p.acquireLock(ctx, session); err != nil {
			return err
		}
		defer func() { err = safeerror.Join("operation failed", err, p.releaseLock(ctx, session)) }()
		if err := p.limitSession(ctx, session); err != nil {
			session.Discard()
			return err
		}
		defer func() { err = safeerror.Join("operation failed", err, p.restoreSession(ctx, session)) }()
		return run(session)
	})
}

// limitSession applies the migration lock and statement limits, and the
// optional search path, to this connection only. Limits are integer
// milliseconds; zero disables each limit.
func (p *Postgres) limitSession(ctx context.Context, session *database.Session) error {
	statement := "SELECT pg_catalog.set_config('lock_timeout', $1, false), pg_catalog.set_config('statement_timeout', $2, false)"
	args := []any{strconv.FormatInt(p.config.StatementLockTimeout.Milliseconds(), 10), strconv.FormatInt(p.config.StatementTimeout.Milliseconds(), 10)}
	if p.config.SearchPath != "" {
		// Validated as a simple identifier, so quoting cannot be escaped. pg_temp
		// is listed last, as the pool's schema scope does: left implicit it would
		// be searched first and session temporary objects could shadow tables.
		statement += ", pg_catalog.set_config('search_path', $3, false)"
		args = append(args, `"`+p.config.SearchPath+`", pg_temp`)
	}
	_, err := session.Exec(ctx, statement, args...)
	return err
}

// restoreSession returns every session setting to the connection's configured
// defaults. A connection that cannot be restored is discarded instead of reused.
func (p *Postgres) restoreSession(ctx context.Context, session *database.Session) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.config.CleanupTimeout)
	defer cancel()
	_, err := session.Exec(cleanup, "RESET lock_timeout")
	if err == nil {
		_, err = session.Exec(cleanup, "RESET statement_timeout")
	}
	if err == nil && p.config.SearchPath != "" {
		_, err = session.Exec(cleanup, "RESET search_path")
	}
	if err != nil {
		session.Discard()
	}
	return err
}

// failure describes the refusal and names the migration and the next safe action.
// It formats only declared identifiers and the database classification, never SQL
// or values. An interrupted nontransactional migration keeps its own error. uncertain
// is the next action when the connection was lost during COMMIT: the history row is part
// of the same transaction, so the history then tells whether the attempt took effect.
func (p *Postgres) failure(key Key, statement int, uncertain string, err error) (*Failure, error) {
	var interrupted *InterruptedMigration
	var classified *database.Error
	complete := false
	inspection := callback.Isolated("inspect migration failure", func() error {
		interrupted, _, complete = errorgraph.As[*InterruptedMigration](err)
		if complete {
			classified, _, complete = errorgraph.As[*database.Error](err)
		}
		return nil
	})
	if interrupted == nil && (inspection != nil || !complete) {
		return nil, safeerror.Wrap("migration failure could not be classified", err)
	}
	if classified == nil {
		return nil, err
	}
	refused := describeFailure(classified, statement)
	if interrupted != nil {
		return refused, err
	}
	name, detail := string(key.Origin)+"/"+string(key.ID), refused.text()
	switch {
	case classified.Outcome() == database.Unknown:
		return refused, safeerror.WrapFault(fault.Conflict, "migration "+name+" has an unknown commit outcome ("+detail+"); "+uncertain, err)
	case classified.Code() == database.LockNotAvailable:
		return refused, safeerror.WrapFault(fault.Timeout, "migration "+name+" could not acquire a table lock within "+p.config.StatementLockTimeout.String()+" ("+detail+"); it was not committed and can be retried after conflicting transactions finish", err)
	case classified.Code() == database.SerializationFailure || classified.Code() == database.Deadlock:
		return refused, safeerror.WrapFault(fault.Conflict, "migration "+name+" conflicted with concurrent work ("+detail+"); it was not committed and can be retried", err)
	default:
		return refused, safeerror.WrapFault(fault.Invalid, "migration "+name+" failed and was not committed ("+detail+")", err)
	}
}

func (p *Postgres) acquireLock(ctx context.Context, session *database.Session) error {
	wait, cancel := context.WithTimeout(ctx, p.config.LockTimeout)
	defer cancel()
	for {
		var acquired bool
		if err := database.ScanOne(wait, session, "SELECT pg_catalog.pg_try_advisory_lock($1)", []any{p.lockKey}, &acquired); err != nil {
			// The driver may report a query interrupted by the lock deadline as a
			// closed connection; the deadline is still the cause.
			if ctx.Err() == nil && wait.Err() == context.DeadlineExceeded {
				return safeerror.WrapFault(fault.Timeout, "migration lock acquisition timed out", wait.Err())
			}
			return err
		}
		if acquired {
			return nil
		}
		timer := time.NewTimer(p.config.LockPollInterval)
		select {
		case <-timer.C:
		case <-wait.Done():
			timer.Stop()
			return safeerror.WrapFault(fault.Timeout, "migration lock acquisition timed out", wait.Err())
		}
	}
}

func (p *Postgres) releaseLock(ctx context.Context, session *database.Session) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.config.CleanupTimeout)
	defer cancel()
	var released bool
	err := database.ScanOne(cleanup, session, "SELECT pg_catalog.pg_advisory_unlock($1)", []any{p.lockKey}, &released)
	if err == nil && !released {
		err = safeerror.NewFault(fault.Conflict, "migration session did not own its expected advisory lock")
	}
	if err != nil {
		session.Discard()
	}
	return err
}

func (p *Postgres) ensureHistory(ctx context.Context, session *database.Session) error {
	if _, err := session.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS "`+p.config.Schema+`"`); err != nil {
		return err
	}
	_, err := session.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+p.table+` (
origin text NOT NULL,
id text NOT NULL,
version text NOT NULL,
checksum text NOT NULL CHECK (checksum ~ '^[0-9a-f]{64}$'),
batch bigint NOT NULL CHECK (batch > 0),
applied_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
PRIMARY KEY (origin, id)
)`)
	return err
}

func (p *Postgres) history(ctx context.Context, executor database.Executor) ([]Applied, error) {
	var kind string
	err := database.ScanOne(ctx, executor, `SELECT c.relkind::text FROM pg_catalog.pg_class AS c
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname = $2`, []any{p.config.Schema, p.config.Table}, &kind)
	if missingRelation(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind != "r" {
		return nil, safeerror.NewFault(fault.Invalid, "migration history relation must be an ordinary table")
	}
	var records []Applied
	err = database.ForEach(ctx, executor, "SELECT origin, id, version, checksum, batch, applied_at FROM "+p.table+" ORDER BY batch, origin, id LIMIT $1", []any{p.config.MaxHistory + 1}, func(row database.Row) (Applied, error) {
		var entry Applied
		var checksum string
		if err := row.Scan(&entry.Key.Origin, &entry.Key.ID, &entry.Version, &checksum, &entry.Batch, &entry.AppliedAt); err != nil {
			return Applied{}, err
		}
		parsed, err := ParseChecksum(checksum)
		if err != nil {
			return Applied{}, err
		}
		entry.Checksum = parsed
		entry.AppliedAt = entry.AppliedAt.UTC()
		return entry, nil
	}, func(entry Applied) error {
		if len(records) >= p.config.MaxHistory {
			return safeerror.NewFault(fault.Invalid, "migration history exceeds configured entry limit")
		}
		records = append(records, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

// apply runs one migration. With an error it returns the position of the
// statement that the database refused, or 0.
func (p *Postgres) apply(ctx context.Context, session *database.Session, item migration, batch int64) (Applied, int, error) {
	if item.entry.Mode == NonTransactional {
		return p.applyNonTransactional(ctx, session, item, batch)
	}
	entry := Applied{Key: item.entry.Key, Version: item.entry.Version, Checksum: item.entry.Checksum, Batch: batch}
	refused := 0
	err := session.Transaction(ctx, func(tx *database.Tx) error {
		for i, statement := range item.statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				refused = i + 1
				return err
			}
		}
		return database.ScanOne(ctx, tx, "INSERT INTO "+p.table+" (origin, id, version, checksum, batch) VALUES ($1, $2, $3, $4, $5) RETURNING applied_at", []any{string(entry.Key.Origin), string(entry.Key.ID), string(entry.Version), entry.Checksum.String(), entry.Batch}, &entry.AppliedAt)
	})
	if err != nil {
		return Applied{}, refused, err
	}
	entry.AppliedAt = entry.AppliedAt.UTC()
	return entry, 0, nil
}

func missingRelation(err error) bool {
	missing := false
	inspection := callback.Isolated("inspect migration relation", func() error {
		missing = errorgraph.Is(err, database.NotFound)
		return nil
	})
	return inspection == nil && missing
}
