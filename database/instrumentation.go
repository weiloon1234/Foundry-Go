package database

import (
	"context"
	"hash/fnv"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/statementmeta"
)

// QueryEvent describes one completed Exec or Query statement. Statement is the
// SQL text as sent: framework statements contain only identifiers, placeholders
// and declared constants, while raw statements contain whatever literals the
// application wrote. Argument values are never exposed.
//
// Duration runs from sending until Exec returned or the Rows stream closed, so
// a streamed query includes the caller's iteration. PoolWait is connection
// acquisition for pool-level statements and zero inside transactions and
// sessions. Rows counts affected (Exec) or returned (Query) rows, -1 when an
// Exec fails, a Query fails to start or the driver could not report the count.
// Code and SQLState are empty on success.
type QueryEvent struct {
	// Role is the endpoint that ran the statement; transactions and sessions run on PrimaryPool.
	Role PoolRole
	// Operation is "exec" for a statement run with Exec and "query" for one that returns a Rows stream.
	Operation string
	// Statement can contain literals written into raw SQL, so treat it as private when you log or export it.
	Statement string
	// Duration does not include PoolWait; for a query it includes the time the caller spent reading rows.
	Duration time.Duration
	// PoolWait is the time spent getting a connection; it is zero inside transactions and sessions.
	PoolWait time.Duration
	// Rows is the affected count of an exec, or the rows read from a query before its stream closed; -1 when an
	// exec fails, a query fails to start or the count is not reported.
	Rows int64
	// Code is the classification of a failed statement, including a failure while reading its rows; empty on
	// success.
	Code Code
	// SQLState is the server's SQLSTATE of a failure; empty on success or when the server reported none.
	SQLState string
}

// QueryObserver receives completed statements synchronously: it runs on an
// owned goroutine while the executing one waits. It must be fast, must not use
// the database and must not retain the context. A panic or runtime.Goexit is
// contained and never changes the statement result.
type QueryObserver func(context.Context, QueryEvent)

// WithQueryObserver installs one statement observer for metrics or tracing.
// Observers are fixed for the pool's lifetime.
func WithQueryObserver(observer QueryObserver) Option {
	return func(settings *poolSettings) error {
		if observer == nil {
			return safeerror.NewFault(fault.Invalid, "database query observer cannot be nil")
		}
		if settings.queryObserver != nil {
			return safeerror.NewFault(fault.Invalid, "database query observer is already configured")
		}
		settings.queryObserver = observer
		return nil
	}
}

// WithSlowQueryLog logs statements taking at least threshold at Warn level
// with role, operation, duration, pool wait, row count, classification, a
// statement fingerprint (FNV-1a of the SQL text) that groups identical
// statements, and call_site, the application file and line that started the statement.
// Neither SQL text nor argument values are logged.
func WithSlowQueryLog(logger *slog.Logger, threshold time.Duration) Option {
	return func(settings *poolSettings) error {
		if logger == nil || threshold <= 0 {
			return safeerror.NewFault(fault.Invalid, "slow query logging requires a logger and a positive threshold")
		}
		settings.slowLogger, settings.slowThreshold = logger, threshold
		return nil
	}
}

// WithSlowQueryThreshold enables slow-statement logging through the owning
// application's logger, which a database Module binds during boot. Direct
// Open/Prepare callers supply a logger with WithSlowQueryLog instead; Start
// rejects a threshold that has no logger.
func WithSlowQueryThreshold(threshold time.Duration) Option {
	return func(settings *poolSettings) error {
		if threshold <= 0 {
			return safeerror.NewFault(fault.Invalid, "slow query threshold must be positive")
		}
		settings.slowThreshold = threshold
		return nil
	}
}

// instrumentation is fixed before Start; nil disables all timing work.
type instrumentation struct {
	observer  QueryObserver
	detector  *StatementDetector
	logger    *slog.Logger
	threshold time.Duration
}

func newInstrumentation(settings poolSettings) *instrumentation {
	if settings.queryObserver == nil && settings.slowThreshold <= 0 && settings.statementDetector == nil {
		return nil
	}
	return &instrumentation{observer: settings.queryObserver, detector: settings.statementDetector, logger: settings.slowLogger, threshold: settings.slowThreshold}
}

// bindRuntimeLogger supplies a Module's application logger for startup and a
// configured slow-statement threshold. Explicit loggers are retained.
func (db *DB) bindRuntimeLogger(logger *slog.Logger) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closing || db.startAttempted {
		return safeerror.NewFault(fault.Closed, "database logger binding is frozen")
	}
	if db.instrument != nil && db.instrument.threshold > 0 && db.instrument.logger == nil {
		db.instrument.logger = logger
	}
	if db.startupLogger == nil {
		db.startupLogger = logger
	}
	return nil
}

func (i *instrumentation) validate() error {
	if i != nil && i.threshold > 0 && i.logger == nil {
		return safeerror.NewFault(fault.Invalid, "slow query threshold requires a logger; use WithSlowQueryLog outside a database Module")
	}
	return nil
}

// statementProbe carries one statement's instrumentation context through the funnel.
// Its zero value records nothing and never reads the clock.
type statementProbe struct {
	hooks              *instrumentation
	role               PoolRole
	wait               time.Duration
	transactionControl bool
	site               string
	// waiting takes slow statements that finish in a goroutine without an application line.
	waiting *slowStatements
}

// slowStatements holds records over the threshold until the goroutine that called the framework
// is back. Rows are decoded, and framework transactions run, in goroutines of their own, whose
// stack does not lead to the application.
type slowStatements struct {
	mu      sync.Mutex
	records []slowStatement
}

type slowStatement struct {
	ctx   context.Context
	event QueryEvent
}

// maxWaitingSlowStatements bounds the records of one transaction, savepoint or result. More
// are logged at once, without the application line.
const maxWaitingSlowStatements = 64

func (w *slowStatements) hold(ctx context.Context, event QueryEvent) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.records) == maxWaitingSlowStatements {
		return false
	}
	w.records = append(w.records, slowStatement{ctx, event})
	return true
}

func (w *slowStatements) flush(probe statementProbe) {
	w.mu.Lock()
	records := w.records
	w.records = nil
	w.mu.Unlock()
	for _, record := range records {
		probe.reportSlow(record.ctx, record.event)
	}
}

func (db *DB) instrumented(role PoolRole) statementProbe {
	if db == nil {
		return statementProbe{}
	}
	return statementProbe{hooks: db.instrument, role: role}
}

// control marks framework-issued transaction commands without changing observer events.
func (p statementProbe) control() statementProbe {
	p.transactionControl = true
	return p
}

func (p statementProbe) locate(ctx context.Context) statementProbe {
	if p.hooks != nil && p.hooks.detector != nil && !p.transactionControl && p.hooks.detector.active(ctx) {
		site := statementmeta.CallSite(ctx)
		if site != statementmeta.Unavailable || p.site == "" {
			p.site = site
		}
	}
	return p
}

// start samples the clock only when instrumentation is enabled.
func (p statementProbe) start() time.Time {
	if p.hooks == nil {
		return time.Time{}
	}
	return time.Now()
}

func (p statementProbe) finish(ctx context.Context, operation, statement string, started time.Time, rows int64, err error) {
	if p.hooks == nil {
		return
	}
	event := QueryEvent{Role: p.role, Operation: operation, Statement: statement, Duration: time.Since(started), PoolWait: p.wait, Rows: rows}
	var classified *Error
	if callback.ErrorAs(err, &classified) && classified != nil {
		event.Code, event.SQLState = classified.Code(), classified.SQLState()
	} else if err != nil {
		event.Code = QueryFailed
	}
	if p.hooks.detector != nil && !p.transactionControl {
		p.hooks.detector.observe(ctx, event, p.site)
	}
	if p.hooks.observer != nil {
		if failed := callback.Isolated("database query observer", func() error { p.hooks.observer(ctx, event); return nil }); failed != nil && p.hooks.logger != nil {
			p.hooks.logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelError, "database query observer failed", slog.Any("diagnostic", errordiag.Describe(failed)))
		}
	}
	if p.hooks.logger != nil && p.hooks.threshold > 0 && event.Duration >= p.hooks.threshold {
		p.reportSlow(ctx, event)
	}
}

// reportSlow runs only for statements over the threshold, so a fast one never walks a stack.
func (p statementProbe) reportSlow(ctx context.Context, event QueryEvent) {
	site := statementmeta.CallSite(ctx)
	if site == statementmeta.Unavailable && p.waiting != nil && p.waiting.hold(ctx, event) {
		return
	}
	fingerprint := fnv.New64a()
	_, _ = fingerprint.Write([]byte(event.Statement))
	attributes := []slog.Attr{slog.String("role", string(event.Role)), slog.String("operation", event.Operation),
		slog.Duration("duration", event.Duration), slog.Duration("pool_wait", event.PoolWait),
		slog.Int64("rows", event.Rows), slog.String("code", diagnosticCode(event.Code)), slog.String("sqlstate", diagnosticState(event.SQLState)),
		slog.String("statement_fingerprint", strconv.FormatUint(fingerprint.Sum64(), 16))}
	if site != statementmeta.Unavailable {
		attributes = append(attributes, slog.String("call_site", site))
	}
	p.hooks.logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelWarn, "slow database statement", attributes...)
}

// Internal write transactions execute in an owned callback goroutine. Preserve
// the entry caller when that goroutine contains no application frame.
func (tx *Tx) instrumented() statementProbe {
	p := tx.owner.instrumented(PrimaryPool)
	p.site = tx.statementSite
	p.waiting = &tx.slow
	return p
}
