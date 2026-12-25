package database

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/statementmeta"
)

// Isolation selects portable PostgreSQL transaction isolation levels.
type Isolation uint8

const (
	// DefaultIsolation leaves the level to the server's default, which PostgreSQL ships as read committed.
	DefaultIsolation Isolation = iota
	// ReadCommitted lets each statement see the rows committed before that statement began.
	ReadCommitted
	// RepeatableRead runs the transaction at PostgreSQL's repeatable read isolation level.
	RepeatableRead
	// Serializable makes committed transactions behave as if they ran one at a time; a conflict fails with
	// SerializationFailure, so run it through Retry.
	Serializable
)

// TxOptions controls one transaction. The zero value uses server defaults.
type TxOptions struct {
	// Isolation selects the transaction's isolation level; DefaultIsolation, the zero value, uses the server default, and an unknown level is refused.
	Isolation Isolation
	// ReadOnly starts the transaction as read-only; the server rejects writes in it.
	ReadOnly bool
}

func (o TxOptions) sqlOptions() (*sql.TxOptions, error) {
	levels := [...]sql.IsolationLevel{sql.LevelDefault, sql.LevelReadCommitted, sql.LevelRepeatableRead, sql.LevelSerializable}
	if int(o.Isolation) >= len(levels) {
		return nil, safeerror.NewFault(fault.Invalid, "invalid transaction isolation")
	}
	return &sql.TxOptions{Isolation: levels[o.Isolation], ReadOnly: o.ReadOnly}, nil
}

func transactionOptions(fn func(*Tx) error, options []TxOptions) (*sql.TxOptions, error) {
	if fn == nil || len(options) > 1 {
		return nil, safeerror.NewFault(fault.Invalid, "transaction needs a callback and at most one option set")
	}
	var selected TxOptions
	if len(options) == 1 {
		selected = options[0]
	}
	return selected.sqlOptions()
}

// TxState describes scope lifetime. A released savepoint has not committed;
// only the outer transaction can produce a Committed database outcome.
type TxState string

const (
	// TxActive is the state while the callback of the transaction or savepoint runs.
	TxActive TxState = "active"
	// TxFinishing is the state after the callback returned, while the scope is committed, released or rolled
	// back.
	TxFinishing TxState = "finishing"
	// TxCommitted reports a confirmed COMMIT; only the outer transaction reaches it.
	TxCommitted TxState = "committed"
	// TxRolledBack reports a confirmed rollback of the transaction or savepoint, or a COMMIT the server
	// rejected.
	TxRolledBack TxState = "rolled_back"
	// TxUnknown reports that a commit, rollback or savepoint release could not be confirmed.
	TxUnknown TxState = "unknown"
	// TxReleased reports a savepoint merged into its parent; the outer transaction can still roll its writes
	// back.
	TxReleased TxState = "savepoint_released"
)

// Tx is a callback-scoped transaction or savepoint. Use it sequentially and
// close query rows before returning from its callback. Overlapping operations
// fail with Busy. An escaped Tx is closed after its callback; it cannot commit
// independently or be reused in a later request.
type Tx struct {
	statementSite string
	owner         *DB
	raw           *sql.Tx
	scope         *operationScope
	classify      classifier
	control       *transactionControl
	mu            sync.Mutex
	state         TxState
	after         []func(context.Context) error
	observers     lifecycle.Observers
	timeSource    clock.Clock
	slow          slowStatements
}

type transactionControl struct {
	sequence atomic.Uint64
	mu       sync.Mutex
	abort    error
	cancel   context.CancelFunc
}

func (c *transactionControl) poison(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.abort = safeerror.Join("operation failed", c.abort, err)
}
func (c *transactionControl) failure() error { c.mu.Lock(); defer c.mu.Unlock(); return c.abort }

// Transaction runs one callback exactly once. Options may contain at most one
// value. Callback failure, panic or Goexit rolls back; no user callback is retried.
// The begin context owns the callback phase. The callback runs in an owned
// goroutine so Goexit cannot bypass rollback. Cancellation is cooperative.
//
// Only statements given tx belong to this transaction. A statement or Transaction
// given the pool inside the callback takes another connection and commits on its
// own, also when this transaction rolls back. It can also wait until a deadline
// ends it: for a row that this transaction has locked, or for a free connection.
//
// Once the callback succeeds, COMMIT runs detached from caller cancellation and
// is bounded by PoolConfig.CommitTimeout, so a client disconnect cannot turn a
// committing transaction into an unknown outcome. ROLLBACK is bounded likewise.
//
// A callback error that contains no database failure is returned with its own
// identity and formatting after a confirmed rollback. Database failures are
// *Error values carrying the transaction Outcome. It is NoCommit when the
// transaction never began, for example because the pool is full.
//
// Successful commit releases the connection before after-commit callbacks run.
// An Error with Outcome()==Committed means persistence succeeded despite a
// callback/release failure. Unknown commit outcomes require reconciliation;
// retrying this whole callback could duplicate external side effects.
func (db *DB) Transaction(ctx context.Context, fn func(*Tx) error, options ...TxOptions) (err error) {
	sqlOptions, err := transactionOptions(fn, options)
	if err != nil {
		return err
	}
	// After-commit work no longer owns a connection, but remains part of the
	// operation that pool shutdown must drain.
	if err := db.own(); err != nil {
		return notCommitted(err)
	}
	defer db.release()
	if sqlOptions == nil || !sqlOptions.ReadOnly {
		db.markWrite(ctx)
	}
	conn, release, err := db.acquire(ctx)
	if err != nil {
		return err
	}
	return runTransaction(ctx, conn, db, db.classify, db.Observers(), db.Clock(), db.config.CommitTimeout, release, fn, sqlOptions)
}

func runTransaction(ctx context.Context, conn *sql.Conn, owner *DB, classify classifier, observers lifecycle.Observers, source clock.Clock, completion time.Duration, release func() error, fn func(*Tx) error, options *sql.TxOptions) (err error) {
	released := false
	defer func() {
		if !released {
			if releaseErr := release(); releaseErr != nil {
				err = safeerror.Join("operation failed", err, releaseErr)
			}
		}
	}()
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	// database/sql and the driver bind COMMIT/ROLLBACK to the BEGIN context.
	// Derive it without caller cancellation, then link the caller only for the
	// callback phase; completion is bounded by its own timer below.
	transaction, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	unlink := context.AfterFunc(lifetime, stop)
	raw, err := conn.BeginTx(transaction, options)
	if err != nil {
		unlink()
		return notCommitted(classify.withCallerDeadline(ctx, "begin", classify.wrap("begin", err)))
	}
	site := owner.instrumented(PrimaryPool).locate(ctx).site
	tx := &Tx{statementSite: site, owner: owner, raw: raw, scope: &operationScope{ctx: lifetime, cancel: cancel}, classify: classify, state: TxActive, control: &transactionControl{cancel: cancel}, observers: observers, timeSource: source}
	// Defensive cleanup also covers a framework panic after BEGIN. SQL rollback
	// is harmless after an already terminal commit/rollback.
	defer raw.Rollback()
	err = invokeScope("transaction callback", func() error { return fn(tx) })
	err = classify.withCallerDeadline(ctx, "transaction", err)
	// Join only when scope cleanup also failed so a lone callback error keeps
	// its exact identity.
	if scopeErr := safeerror.Join("operation failed", tx.finishScope(), tx.control.failure()); scopeErr != nil {
		err = safeerror.Join("operation failed", err, scopeErr)
	}
	// Only now are rows closed that the callback left open, and their statements measured.
	tx.slow.flush(owner.instrumented(PrimaryPool))
	if err == nil {
		err = classify.wrap("transaction", lifetime.Err())
	}
	// A false result means caller cancellation already ended the transaction
	// context; database/sql then owns the automatic rollback.
	if !unlink() && err == nil {
		err = classify.wrap("transaction", lifetime.Err())
	}
	timer := time.AfterFunc(completion, stop)
	defer timer.Stop()
	if err != nil {
		rollbackErr := raw.Rollback()
		confirmed := rollbackErr == nil
		if rollbackErr == sql.ErrTxDone {
			rollbackErr = nil
		} // begin-context auto rollback owns cleanup; its result is unavailable
		classified, application := classify.scope("transaction", err)
		if confirmed {
			tx.setState(TxRolledBack)
		} else {
			tx.setState(TxUnknown)
			rollbackErr = safeerror.Join("operation failed", rollbackErr, discardConnection(conn))
		}
		if classified == nil {
			// Application failures keep their identity. An unconfirmed rollback
			// still reports that no commit occurred through a database error.
			if confirmed {
				return application
			}
			cause := rollbackErr
			if cause == nil {
				cause = lifetime.Err()
			}
			return safeerror.Join("operation failed", application, classify.failedRollback(cause))
		}
		if confirmed {
			classified.outcome = RolledBack
		} else {
			classified.outcome = NoCommit
		}
		var rollback error
		if rollbackErr != nil {
			rollback = classify.failedRollback(rollbackErr)
		}
		return safeerror.Retain(err, safeerror.Join("operation failed", presentFailure(classified), rollback))
	}
	if commitErr := raw.Commit(); commitErr != nil {
		classified := safeerror.UnwrapOwned(classify.wrap("commit", commitErr)).(*Error)
		if classified.detail.CommitRejected {
			classified.outcome = RolledBack
			tx.setState(TxRolledBack)
		} else {
			classified.outcome = Unknown
			classified.detail.Code = CommitUnknown
			tx.setState(TxUnknown)
			// The commit may have happened: keep reads on the primary.
			if options == nil || !options.ReadOnly {
				owner.markWrite(ctx)
			}
			return safeerror.Join("operation failed", presentFailure(classified), classify.wrap("discard uncertain commit", discardConnection(conn)))
		}
		return presentFailure(classified)
	}
	timer.Stop()
	tx.setState(TxCommitted)
	// Mark on COMMIT too, so a long transaction does not consume its own
	// read-your-writes window.
	if options == nil || !options.ReadOnly {
		owner.markWrite(ctx)
	}
	var failures []error
	released = true
	if err := release(); err != nil {
		failures = append(failures, err)
	}
	callbacks := tx.callbacks()
	if len(callbacks) > 0 {
		// A new variable: reassigning ctx would move it to the heap for every transaction.
		located := statementmeta.CaptureSite(ctx)
		for _, fn := range callbacks {
			if err := callback.Isolated("after commit", func() error { return afterCommitFailure(fn(located)) }); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return afterCommitFailure(safeerror.Join("operation failed", failures...))
}

// Wrap application errors before callback isolation formats them, retaining the
// committed outcome and cause without invoking application Error/Format methods.
func afterCommitFailure(cause error) error {
	if cause == nil {
		return nil
	}
	return presentFailure(&Error{operation: "after commit", detail: Detail{Code: AfterCommitFailed}, outcome: Committed, cause: cause})
}

func (tx *Tx) setState(state TxState) { tx.mu.Lock(); defer tx.mu.Unlock(); tx.state = state }

// State returns a synchronized snapshot of the transaction scope's lifecycle state.
func (tx *Tx) State() TxState { tx.mu.Lock(); defer tx.mu.Unlock(); return tx.state }

func (tx *Tx) enter() (func() error, error) {
	return tx.scope.enter()
}

func (tx *Tx) finishScope() error {
	tx.setState(TxFinishing)
	return tx.scope.finish()
}

func (tx *Tx) callbacks() []func(context.Context) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return append([]func(context.Context) error(nil), tx.after...)
}

// AfterCommit registers process-local work. Registration order is retained;
// failures are collected without skipping later callbacks. Savepoint callbacks
// reach the outer transaction only after successful release. These callbacks
// have no crash durability; enqueue durable publication through the outbox layer.
func (tx *Tx) AfterCommit(fn func(context.Context) error) error {
	if fn == nil {
		return safeerror.NewFault(fault.Invalid, "after-commit callback is nil")
	}
	release, err := tx.enter()
	if err != nil {
		return err
	}
	defer release()
	tx.mu.Lock()
	defer tx.mu.Unlock()
	tx.after = append(tx.after, fn)
	return nil
}

// Exec executes a parameterized statement within this transaction scope without committing it.
func (tx *Tx) Exec(ctx context.Context, statement string, arguments ...any) (result Result, err error) {
	return tx.scope.exec(ctx, tx.raw, tx.classify, tx.instrumented(), statement, arguments)
}

// Query opens a result stream within this transaction scope without committing it.
// Close the stream before starting another operation on the scope.
func (tx *Tx) Query(ctx context.Context, statement string, arguments ...any) (*Rows, error) {
	return tx.owner.attachEncryption(tx.scope.query(ctx, tx.raw, tx.classify, tx.instrumented(), tx.observers, statement, arguments))
}

// An operation may have a tighter context, but it cannot outlive the transaction
// or savepoint's context even if its caller supplied context.Background().
func (tx *Tx) operationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return tx.scope.context(ctx)
}

// BelongsTo checks pool ownership without I/O. Infrastructure adapters use it
// before joining an application's transaction. It is not authorization and does
// not establish that the transaction is still active; normal operations enforce
// lifetime. Savepoints and connection-scoped transactions retain the same owner.
func (tx *Tx) BelongsTo(db *DB) bool { return tx != nil && db != nil && tx.owner == db }

// SharesTransaction reports whether two scopes belong to the same outer SQL
// transaction, including nested savepoints. It performs no I/O and does not
// prove either scope is active. Independent transactions from one pool differ.
func (tx *Tx) SharesTransaction(other *Tx) bool {
	return tx != nil && other != nil && tx.control != nil && tx.control == other.control
}
