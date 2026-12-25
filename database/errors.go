// Package database owns execution and transaction contracts shared by Foundry's
// generated query APIs and infrastructure adapters. SQL strings and scan targets
// are explicit raw boundaries; model-specific compile-time guarantees belong to
// generated APIs rather than arbitrary SQL.
package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// Code classifies a database failure without matching driver error messages.
// Use errors.Is(err, database.UniqueViolation), for example.
type Code string

const (
	// QueryFailed is the fallback code of a database failure that no other code describes, including one the
	// adapter cannot classify.
	QueryFailed Code = "query_failed"
	// NotFound is the code of a query that requires exactly one row and finds none, such as orm.RequireKey.
	NotFound Code = "not_found"
	// TooManyRows is the code of a result with more rows than the operation allows, such as a second row in
	// ScanOne or in a single-row relation.
	TooManyRows Code = "too_many_rows"
	// Unavailable is the code of a lost, refused or rejected connection, a server shutting down, or a server
	// with no free connection slot.
	Unavailable Code = "unavailable"
	// Canceled is the code of a failure caused by context cancellation; a cancellation made by the server is
	// QueryCanceled.
	Canceled Code = "canceled"
	// DeadlineExceeded is the code of an expired deadline: the caller's context, ConnectTimeout, AcquireTimeout
	// or a network timeout. An AcquireTimeout expiry also matches fault.Overloaded.
	DeadlineExceeded Code = "deadline_exceeded"
	// Closed is the code for using a pool after Close, or rows, a transaction or a session after it has ended.
	Closed Code = "closed"
	// NotReady is the code for using a pool that Start has not made ready, or a zero PrimaryExecutor. Start
	// returns it for a Module pool started before the module has bound it.
	NotReady Code = "not_ready"
	// Busy is the code for overlapping operations on one Tx or Session, and for a scope callback that returns
	// with rows open or work unfinished.
	Busy Code = "busy"
	// UniqueViolation is the code of a unique-constraint failure; the PostgreSQL adapter maps SQLSTATE 23505 to it.
	UniqueViolation Code = "unique_violation"
	// ForeignKeyViolation is the code of a foreign-key constraint failure; the PostgreSQL adapter maps SQLSTATE 23503 to it.
	ForeignKeyViolation Code = "foreign_key_violation"
	// CheckViolation is the code of a check-constraint failure; the PostgreSQL adapter maps SQLSTATE 23514 to it.
	CheckViolation Code = "check_violation"
	// NotNullViolation is the code of a not-null constraint failure; the PostgreSQL adapter maps SQLSTATE 23502
	// to it.
	NotNullViolation Code = "not_null_violation"
	// SerializationFailure is the code of a conflict with a concurrent transaction (SQLSTATE 40001). Retry runs
	// a rolled back transaction again.
	SerializationFailure Code = "serialization_failure"
	// Deadlock is the code of a transaction the server aborted to break a deadlock (SQLSTATE 40P01). Retry runs
	// a rolled back transaction again.
	Deadlock Code = "deadlock"
	// CommitUnknown reports that a commit or a single-statement write may or may not have happened. Check the
	// stored data before repeating it.
	CommitUnknown Code = "commit_unknown"
	// AfterCommitFailed reports a failure after a successful commit, from an AfterCommit callback or the
	// connection release. The data is saved, so do not repeat the transaction.
	AfterCommitFailed Code = "after_commit_failed"
	// QueryCanceled is a server-side cancellation, such as statement_timeout or
	// an administrator request. Caller context cancellation remains Canceled.
	QueryCanceled Code = "query_canceled"
	// LockNotAvailable reports NOWAIT or lock_timeout expiry. The statement did
	// not acquire its lock; retry policy belongs to the caller.
	LockNotAvailable Code = "lock_not_available"
	// ExclusionViolation is the code of an exclusion-constraint failure; the PostgreSQL adapter maps SQLSTATE
	// 23P01 to it.
	ExclusionViolation Code = "exclusion_violation"
	// RestrictViolation is the code of a restrict-constraint failure; the PostgreSQL adapter maps SQLSTATE 23001 to it.
	RestrictViolation Code = "restrict_violation"
	// ReadOnlyTransaction is the code of a write refused because the transaction or the server is read-only
	// (SQLSTATE 25006).
	ReadOnlyTransaction Code = "read_only_sql_transaction"
	// StringDataRightTruncation is the code of a value too long for its column type (SQLSTATE 22001).
	StringDataRightTruncation Code = "string_data_right_truncation"
	// InvalidTextRepresentation is the code of text the server cannot read as the target type, such as a
	// malformed uuid (SQLSTATE 22P02).
	InvalidTextRepresentation Code = "invalid_text_representation"
	// NumericValueOutOfRange is the code of a number outside the range or precision of its type (SQLSTATE
	// 22003).
	NumericValueOutOfRange Code = "numeric_value_out_of_range"
	// InvalidDatetimeFormat is the code of text that is not in a readable date or time format (SQLSTATE 22007).
	InvalidDatetimeFormat Code = "invalid_datetime_format"
	// DatetimeFieldOverflow is the code of a date or time with a field out of range, such as month 13 (SQLSTATE
	// 22008).
	DatetimeFieldOverflow Code = "datetime_field_overflow"
	// DivisionByZero is the code of a statement that divided by zero (SQLSTATE 22012).
	DivisionByZero Code = "division_by_zero"
	// DataException covers other invalid values rejected by the server.
	DataException Code = "data_exception"
	// ObjectInUse is the code of a statement refused because its target is in use, such as dropping a database
	// with open connections (SQLSTATE 55006).
	ObjectInUse Code = "object_in_use"
	// InsufficientResources covers server disk, memory and configured limits.
	// Connection-slot exhaustion remains Unavailable.
	InsufficientResources Code = "insufficient_resources"
	// IdleInTransactionTimeout is the code of a session the server ended because it sat idle in a transaction
	// past idle_in_transaction_session_timeout (SQLSTATE 25P03).
	IdleInTransactionTimeout Code = "idle_in_transaction_timeout"
)

// Error returns the classification code as text.
func (c Code) Error() string { return string(c) }

// Outcome distinguishes a transaction's database outcome from callback success.
type Outcome string

const (
	// Unspecified is the outcome of an ordinary operation error after the operation got a connection; it makes no
	// claim about what was persisted.
	Unspecified Outcome = "unspecified"
	// NoCommit marks a failure known not to have committed anything, such as an operation that got no connection
	// or a transaction that never began.
	NoCommit Outcome = "no_commit"
	// Committed marks a failure after the transaction committed, such as a failing after-commit callback; the data is persisted.
	Committed Outcome = "committed"
	// RolledBack marks a failure after a confirmed rollback, or after the adapter confirmed the server rejected the statement or the commit; nothing was committed.
	RolledBack Outcome = "rolled_back"
	// Unknown marks a failure whose commit may or may not have happened; the error carries CommitUnknown and needs reconciliation, not a blind retry.
	Unknown Outcome = "unknown"
)

// Detail is the safe, structured classification produced by a driver adapter.
// Schema, Table, Constraint and SQLState are metadata, never query text,
// arguments or detail messages. CommitRejected is true only when the server
// confirms no commit.
// StatementRejected is true only when the adapter confirms a failed statement
// outside an explicit transaction did not commit: it was never sent, or the
// server rejected it before its implicit transaction could complete. Adapters
// must leave it false for connection loss, cancellation or unknown completion.
type Detail struct {
	// Code is the classification; empty means QueryFailed. An error that matches a context error,
	// sql.ErrNoRows, a finished connection or transaction, or driver.ErrBadConn gets the code for that instead.
	Code Code
	// SQLState is the server's five-character SQLSTATE; empty when the failure did not come from the server.
	SQLState string
	// Constraint is the name of the constraint the server reports; empty when it names none.
	Constraint string
	// Schema is the schema of the relation the server reports; empty when it names none.
	Schema string
	// Table is the table the server reports; empty when it names none.
	Table string
	// CommitRejected set for a failed COMMIT makes the outcome RolledBack; otherwise the outcome is Unknown
	// with CommitUnknown.
	CommitRejected bool
	// StatementRejected set for a failed framework single-statement write makes its outcome RolledBack; without
	// it, a statement that may have been sent is Unknown.
	StatementRejected bool
}

// Error retains the driver cause while formatting only operation and code.
// Unwrapped causes may contain SQL, values or credentials; do not log them.
type Error struct {
	diagnostic []fault.Attribute
	operation  string
	detail     Detail
	outcome    Outcome
	cause      error
	// notSent follows database/sql's ErrBadConn contract: the operation was
	// not performed and may be retried on another connection.
	notSent bool
}

// Error returns the operation and classification without formatting the driver cause.
func (e *Error) Error() string { return "database " + e.operation + ": " + e.detail.Code.Error() }

// GoString returns the same safe text as Error.
func (e *Error) GoString() string { return e.Error() }

// Unwrap returns the retained cause, which may contain private driver details.
func (e *Error) Unwrap() error { return e.cause }

// Is reports whether target is the same database classification code.
func (e *Error) Is(target error) bool { code, ok := target.(Code); return ok && e.detail.Code == code }

// Code returns the database failure classification.
func (e *Error) Code() Code { return e.detail.Code }

// SQLState returns the adapter-reported SQLSTATE, if available.
func (e *Error) SQLState() string { return e.detail.SQLState }

// Constraint returns the adapter-reported constraint name, if available.
func (e *Error) Constraint() string { return e.detail.Constraint }

// Schema returns the server-reported relation namespace. Example: failure.Schema().
func (e *Error) Schema() string { return e.detail.Schema }

// Table returns the server-reported relation name. Example: failure.Table().
func (e *Error) Table() string { return e.detail.Table }

// Outcome returns the recorded database outcome, independently of callback success.
func (e *Error) Outcome() Outcome { return e.outcome }

// FoundryDiagnostic contributes the safe classification to redacted failure
// diagnostics. Adapter metadata and public operation text remain private.
func (e *Error) FoundryDiagnostic(seal errordiag.Seal) []fault.Attribute {
	if !seal.Valid() || e == nil {
		return nil
	}
	return slices.Clone(e.diagnostic)
}

type classifier func(error) Detail

// withCallerDeadline repairs cancellation reported by a derived context after
// the caller's deadline. Keep the original graph and transaction outcome; a
// server cancellation or uncertain commit must retain its own classification.
func (classify classifier) withCallerDeadline(ctx context.Context, operation string, err error) error {
	if err == nil || ctx.Err() != context.DeadlineExceeded {
		return err
	}
	var result *Error
	failed := callback.Isolated("classify database deadline", func() error {
		canceled := false
		complete := errorgraph.Walk(err, func(current error) bool {
			canceled = canceled || errorgraph.Matches(current, context.Canceled) || errorgraph.Matches(current, Canceled)
			return true
		})
		if !complete || !canceled {
			return nil
		}
		classified := classify.inspect(operation, err)
		switch classified.detail.Code {
		case DeadlineExceeded, QueryCanceled, CommitUnknown, AfterCommitFailed:
			return nil
		}
		classified.detail.Code = DeadlineExceeded
		classified.cause = safeerror.Join("operation failed", context.DeadlineExceeded, err)
		result = classified
		return nil
	})
	if failed != nil {
		return presentFailure(&Error{operation: operation, detail: Detail{Code: QueryFailed}, cause: safeerror.Join("operation failed", err, failed)})
	}
	if result == nil {
		return err
	}
	return presentFailure(result)
}

func (classify classifier) wrap(operation string, err error) error {
	if err == nil {
		return nil
	}
	// Error traversal is extension code too, including returned callback errors.
	// Keep the pool/transaction owner until inspection actually exits.
	revealed := safeerror.Reveal("database operation failed", err)
	var result *Error
	failed := callback.Isolated("classify database failure", func() error {
		result = classify.inspect(operation, revealed)
		return nil
	})
	if failed != nil {
		return presentFailure(&Error{operation: operation, detail: Detail{Code: QueryFailed}, outcome: Unspecified, cause: safeerror.Join("operation failed", revealed, failed)})
	}
	return presentFailure(result)
}

// invokeScope runs a scope callback in an owned goroutine. An ordinary returned
// error keeps its exact identity and formatting; panic and Goexit still become
// callback isolation faults.
func invokeScope(operation string, fn func() error) error {
	var returned error
	isolated := callback.Isolated(operation, func() error {
		returned = fn()
		return nil
	})
	if isolated != nil {
		return isolated
	}
	return returned
}

// scope classifies a callback scope's combined failure. Failures containing a
// framework database classification, or whose graph cannot be inspected
// completely, become *Error so the owner can attach its outcome. Application
// callback errors keep their own identity and formatting; the owner reports
// any rollback uncertainty separately.
func (classify classifier) scope(operation string, err error) (*Error, error) {
	if err == nil {
		return nil, nil
	}
	var result *Error
	application := false
	failed := callback.Isolated("classify database scope failure", func() error {
		found := false
		complete := errorgraph.Walk(err, func(current error) bool {
			_, found = errorgraph.AsShallow[*Error](current)
			return !found
		})
		if complete && !found {
			application = true
			return nil
		}
		result = classify.inspect(operation, err)
		return nil
	})
	if failed != nil {
		return &Error{operation: operation, detail: Detail{Code: QueryFailed}, outcome: Unspecified, cause: safeerror.Join("operation failed", err, failed)}, nil
	}
	if application {
		return nil, err
	}
	return result, nil
}

// scoped returns an application failure unchanged or its database classification.
func (classify classifier) scoped(operation string, err error) error {
	classified, application := classify.scope(operation, err)
	if classified != nil {
		return presentFailure(classified)
	}
	return application
}

func (classify classifier) inspect(operation string, err error) *Error {
	var prior *Error
	matched := false
	complete := errorgraph.Walk(err, func(current error) bool {
		prior, matched = errorgraph.AsShallow[*Error](current)
		return !matched
	})
	if !complete || matched && prior == nil {
		// Do not hand an unbounded graph to the driver classifier. Preserve the
		// private cause, while transaction ownership determines commit/rollback.
		return &Error{operation: operation, detail: Detail{Code: QueryFailed}, outcome: Unspecified, cause: err}
	}
	if matched {
		return &Error{operation: operation, detail: prior.detail, outcome: prior.outcome, cause: err}
	}
	detail := Detail{Code: QueryFailed}
	if classify != nil {
		detail = classify(err)
	}
	if detail.Code == "" {
		detail.Code = QueryFailed
	}
	switch {
	case errorgraph.Is(err, context.DeadlineExceeded):
		detail.Code = DeadlineExceeded
	case errorgraph.Is(err, context.Canceled):
		detail.Code = Canceled
	case errorgraph.Is(err, sql.ErrNoRows):
		detail.Code = NotFound
	case errorgraph.Is(err, sql.ErrConnDone), errorgraph.Is(err, sql.ErrTxDone):
		detail.Code = Closed
	case errorgraph.Is(err, driver.ErrBadConn):
		detail.Code = Unavailable
	}
	return &Error{operation: operation, detail: detail, outcome: Unspecified, cause: err, notSent: errorgraph.Is(err, driver.ErrBadConn)}
}

// statementOutcome labels a failure of one statement outside an explicit
// transaction. Only adapter-confirmed rejection or database/sql's not-performed
// contract proves no commit; every other failure after acquisition is Unknown.
func statementOutcome(err error) error {
	classified, ok := safeerror.UnwrapOwned(err).(*Error)
	if !ok || classified == nil {
		return err
	}
	switch {
	case classified.notSent:
		classified.outcome = NoCommit
	case classified.detail.StatementRejected:
		classified.outcome = RolledBack
	default:
		classified.outcome = Unknown
		classified.detail.Code = CommitUnknown
	}
	return presentFailure(classified)
}

// failedRollback classifies a rollback that nothing confirmed. COMMIT was never sent, so
// nothing was committed.
func (classify classifier) failedRollback(cause error) error {
	rollback, _ := safeerror.UnwrapOwned(classify.wrap("rollback", cause)).(*Error)
	if rollback == nil {
		rollback = &Error{operation: "rollback", detail: Detail{Code: QueryFailed}}
	}
	rollback.outcome = NoCommit
	return presentFailure(rollback)
}

// notCommitted labels a failure from before the first statement of the work, such as an
// exhausted pool or a lost BEGIN. Nothing ran, so nothing can have been committed.
func notCommitted(err error) error {
	classified, ok := safeerror.UnwrapOwned(err).(*Error)
	if !ok || classified == nil {
		return err
	}
	classified.outcome, classified.notSent = NoCommit, true
	classified.captureDiagnostic(true)
	if _, owned := safeerror.OwnedMessage(err); !owned {
		return err
	}
	return safeerror.WithAttributes(err, classified, classified.diagnostic)
}

func failure(operation string, code Code) error {
	value := &Error{operation: operation, detail: Detail{Code: code}, outcome: Unspecified}
	return presentFailure(value)
}

// poolExhausted marks an AcquireTimeout expiry while the caller's context was
// still live: temporary capacity exhaustion before the operation started. The
// classification code is kept; fault.Overloaded joins the cause so transports
// report a retryable 503 with a short retry hint.
func poolExhausted(err error) error {
	classified, ok := safeerror.UnwrapOwned(err).(*Error)
	if !ok || classified == nil {
		return err
	}
	classified.cause = safeerror.Join("operation failed", safeerror.NewFault(fault.Overloaded, "database pool acquisition timed out"), classified.cause)
	classified.notSent = true
	return safeerror.Retain(err, classified)
}

// FoundryStatementUnknown labels a failure observed after a framework
// autocommit statement was sent, such as a result that could not be decoded:
// the statement's implicit transaction may already have committed.
func FoundryStatementUnknown(seal sqlowner.OutcomeSeal, operation string, cause error) error {
	if !seal.Valid() {
		return safeerror.NewFault(fault.Invalid, "invalid SQL owner capability")
	}
	return presentFailure(&Error{operation: operation, detail: Detail{Code: CommitUnknown}, outcome: Unknown, cause: cause})
}

// NewError constructs a classified framework failure without a driver cause.
// Typed query layers use it for results such as a required row that is absent,
// so every database outcome is inspected through the same *Error contract.
func NewError(operation string, code Code) error {
	if code == "" {
		code = QueryFailed
	}
	failure := &Error{operation: operation, detail: Detail{Code: code}, outcome: Unspecified}
	failure.captureDiagnostic(false)
	return failure
}
