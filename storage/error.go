package storage

import (
	"fmt"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/value"
)

// Code is comparable with errors.Is; provider causes are retained but redacted.
type Code string

const (
	// NotFound is the code when the selected object or version does not exist.
	NotFound Code = "storage_not_found"
	// Forbidden is the code when the provider or file system denies access, when PublicURL is
	// called on a private disk, or when credentials are too close to expiry to sign a link.
	Forbidden Code = "storage_forbidden"
	// RehearsalLimitExceeded is the code when a deployment rehearsal refuses a conditional write
	// whose Size is unset or above the runtime cap.
	RehearsalLimitExceeded Code = "storage_rehearsal_limit_exceeded"
	// Unsupported is the code of an operation or option the adapter or disk does not support, such as a conditional write or object metadata its capabilities lack.
	Unsupported Code = "storage_unsupported"
	// PreconditionFailed is the code when a write, read or delete condition does not hold, such as
	// IfAbsent on an existing object. S3 AbortUpload also reports it for a key being written.
	PreconditionFailed Code = "storage_precondition_failed"
	// RangeNotSatisfiable is the code when a range starts at or beyond the end of the object,
	// including any range of an empty object.
	RangeNotSatisfiable Code = "storage_range_not_satisfiable"
	// LimitExceeded is the code when a size or count bound is exceeded, such as MaxObjectBytes, a
	// ReadBytes maximum or the local store's MaxScan budget.
	LimitExceeded Code = "storage_limit_exceeded"
	// Invalid is the code of refused options, configuration and cursors. A malformed object key,
	// prefix or disk ID is reported as fault.Invalid instead.
	Invalid Code = "storage_invalid"
	// Unavailable is the code of other provider or file system failures, cancellation, timeouts and
	// exhausted capacity (which also matches fault.Overloaded). Check Error.Outcome before
	// repeating a write.
	Unavailable Code = "storage_unavailable"
	// IntegrityFailed is the code when bytes or metadata contradict what was declared or recorded,
	// such as a checksum or size mismatch or a corrupt record.
	IntegrityFailed Code = "storage_integrity_failed"
	// Closed is the code when the disk, adapter or reader is closed, also when that happens while a
	// call waits for capacity.
	Closed Code = "storage_closed"
)

// Error returns the classification string.
func (c Code) Error() string { return string(c) }

// Operation identifies the storage action associated with a failure.
type Operation string

const (
	// PutOperation marks a failed write: Put, PutBytes, PutFile or the write half of a streamed
	// copy.
	PutOperation Operation = "put"
	// OpenOperation marks a failed open or stream read, and failures to construct or start a disk
	// or adapter. Read options that a disk does not support report it too, also from Stat.
	OpenOperation Operation = "open"
	// StatOperation marks a failed Stat or Exists; a malformed ETag or version ID reports it too.
	StatOperation Operation = "stat"
	// DeleteOperation marks a failed delete or cleanup: Delete, DeleteMany, the local Prune and S3
	// AbortUpload.
	DeleteOperation Operation = "delete"
	// ListOperation marks a failed List or S3 ListUploads.
	ListOperation Operation = "list"
	// CopyOperation marks a copy refused or failed as a whole. The read and write of a streamed
	// CopyTo report OpenOperation and PutOperation.
	CopyOperation Operation = "copy"
	// MoveOperation marks a refusal by MoveTo itself; failures of its stat, copy and delete steps
	// report their own operations.
	MoveOperation Operation = "move"
	// SignOperation marks a failed public URL, signed link or signed form.
	SignOperation Operation = "sign"
	// CloseOperation marks a failure to close a disk, reader or adapter.
	CloseOperation Operation = "close"
)

// Outcome describes visibility of a mutation, not an instruction to retry.
// Applied errors can follow successful publication but failed cleanup/durability.
// Unknown means the caller must reconcile; no automatic mutation retry is safe.
type Outcome uint8

const (
	// NotApplicable is the zero Outcome, reported by failed reads, listings and signatures, which
	// change nothing. One refused before it starts, for example for capacity, reports Unchanged.
	NotApplicable Outcome = iota
	// Unchanged means the failed operation did not change any stored object.
	Unchanged
	// Applied means the change was made although an error is returned; do not repeat it blindly.
	Applied
	// Unknown means the change may or may not have happened; check the key, for example with Stat,
	// before repeating it.
	Unknown
)

// CleanupID identifies provider cleanup work (for example a multipart upload).
// It is opaque diagnostic data; ordinary formatting deliberately hides it.
type CleanupID struct{ text string }

// NewCleanupID wraps an opaque cleanup reference without validating it.
func NewCleanupID(text string) CleanupID { return CleanupID{text: text} }

// Value explicitly returns the opaque cleanup reference.
func (id CleanupID) Value() string { return id.text }

// Format writes a label without exposing the cleanup reference.
func (CleanupID) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("storage cleanup reference")) }

// Error retains a storage classification, operation, mutation outcome and redacted cause.
type Error struct {
	code      Code
	operation Operation
	outcome   Outcome
	cause     error
	cleanup   value.Optional[CleanupID]
}

// Failure creates a classified error retaining cause without formatting it.
func Failure(code Code, op Operation, outcome Outcome, cause error) *Error {
	return &Error{code: code, operation: op, outcome: outcome, cause: cause}
}

// Error returns the classification and operation without formatting the cause.
func (e *Error) Error() string {
	if e.code == RehearsalLimitExceeded {
		return fmt.Sprintf("%s: %s: reduced-fidelity rehearsal conditional write exceeds runtime cap", e.code, e.operation)
	}
	return fmt.Sprintf("%s: %s", e.code, e.operation)
}

// Format writes the classification and operation without exposing the cause.
func (e *Error) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte(e.Error())) }

// LogValue returns the classification and operation without exposing the cause.
func (e *Error) LogValue() slog.Value { return slog.StringValue(e.Error()) }

// Unwrap returns the retained cause.
func (e *Error) Unwrap() error { return e.cause }

// Is reports whether target is the same storage Code.
func (e *Error) Is(target error) bool { code, ok := target.(Code); return ok && code == e.code }

// Code returns the storage failure classification.
func (e *Error) Code() Code { return e.code }

// Operation returns the operation that failed.
func (e *Error) Operation() Operation { return e.operation }

// Outcome returns the reported mutation visibility.
func (e *Error) Outcome() Outcome { return e.outcome }

// Cleanup returns the optional provider cleanup reference.
func (e *Error) Cleanup() value.Optional[CleanupID] { return e.cleanup }

// WithCleanup returns a copy carrying id, leaving the receiver unchanged.
func (e *Error) WithCleanup(id CleanupID) *Error {
	next := *e
	next.cleanup = value.Set(id)
	return &next
}
