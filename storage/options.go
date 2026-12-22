package storage

import (
	"math"
	"time"

	"github.com/weiloon1234/Foundry-Go/value"
)

// ByteRange requests up to Length bytes from Offset. The returned range is
// clipped at EOF. An empty object or starting beyond EOF is unsatisfiable.
type ByteRange struct {
	// Offset is the zero-based first byte to read; a negative value is refused.
	Offset int64
	// Length is the most bytes to return and must be positive; the range is clipped at the end of
	// the object.
	Length int64
}

// Validate rejects negative offsets, nonpositive lengths and overflowing ranges.
func (r ByteRange) Validate() error {
	if r.Offset < 0 || r.Length <= 0 || r.Offset > math.MaxInt64-r.Length {
		return newFailure(Invalid, OpenOperation, NotApplicable, nil)
	}
	return nil
}

// Resolve clips the range to size or reports an invalid or unsatisfiable range.
func (r ByteRange) Resolve(size int64) (offset, length int64, err error) {
	if err = r.Validate(); err != nil {
		return
	}
	if size <= 0 || r.Offset >= size {
		return 0, 0, newFailure(RangeNotSatisfiable, OpenOperation, NotApplicable, nil)
	}
	return r.Offset, min(r.Length, size-r.Offset), nil
}

// WriteCondition declares an atomic publication precondition; zero permits
// unconditional writes.
type WriteCondition struct {
	absent bool
	match  ETag
}

// IfAbsent requires the destination object to be absent when publishing.
func IfAbsent() WriteCondition { return WriteCondition{absent: true} }

// IfMatch validates a nonempty strong validator and requires it to match when publishing.
func IfMatch(tag ETag) (WriteCondition, error) {
	if tag == "" {
		return WriteCondition{}, newFailure(Invalid, PutOperation, Unchanged, nil)
	}
	if err := tag.Validate(); err != nil {
		return WriteCondition{}, err
	}
	return WriteCondition{match: tag}, nil
}

// RequiresAbsence reports whether publication requires a missing destination.
func (c WriteCondition) RequiresAbsence() bool { return c.absent }

// Match returns the required validator, or an empty tag when none is required.
func (c WriteCondition) Match() ETag { return c.match }

// PutOptions declares publication metadata, optional exact size and checksum, and write
// conditions.
type PutOptions struct {
	// ContentType is stored with the object; empty stores Binary (CopyTo uses the source's type).
	ContentType MediaType
	// Size is the exact source length when known, and a source of another length fails the write. A
	// negative value or one above MaxObjectBytes is refused before reading.
	Size value.Optional[int64]
	// Checksum is the expected SHA-256 of the whole content; on a mismatch the write fails with
	// IntegrityFailed and publishes nothing.
	Checksum value.Optional[SHA256]
	// Condition is IfAbsent or IfMatch; the zero value overwrites unconditionally. A disk without
	// that capability refuses it as Unsupported.
	Condition WriteCondition
	// Metadata is optional provider object metadata. Adapters without
	// Capabilities.ObjectMetadata reject a nonzero value before consuming input.
	Metadata ObjectMetadata
}

// Validate checks supplied metadata, conditions and declared size against maximum.
func (o PutOptions) Validate(maximum int64) error {
	if o.ContentType != "" {
		if err := o.ContentType.Validate(); err != nil {
			return err
		}
	}
	if size, present := o.Size.Get(); present && (size < 0 || size > maximum) {
		return newFailure(LimitExceeded, PutOperation, Unchanged, nil)
	}
	if err := o.Metadata.Validate(); err != nil {
		return err
	}
	return o.Condition.match.Validate()
}

// ReadOptions selects an optional byte range, validator and immutable object version.
type ReadOptions struct {
	// Range reads part of the object; unset reads all of it. Stat refuses it.
	Range value.Optional[ByteRange]
	// IfMatch reads only while the object has this ETag, else PreconditionFailed; empty checks
	// nothing.
	IfMatch ETag
	// Version reads that retained version; empty reads the current object. It needs
	// Capabilities.Versions.
	Version VersionID
}

// Validate checks range, validator and version syntax without checking provider support.
func (o ReadOptions) Validate() error {
	if r, ok := o.Range.Get(); ok {
		if err := r.Validate(); err != nil {
			return err
		}
	}
	if err := o.IfMatch.Validate(); err != nil {
		return err
	}
	return o.Version.Validate()
}

// DeleteOptions selects an optional validator or immutable version for deletion.
type DeleteOptions struct {
	// IfMatch deletes only while the object has this ETag; a changed or missing object is
	// PreconditionFailed.
	IfMatch ETag
	// Version permanently deletes exactly that retained version; empty deletes the key, which on a
	// versioned bucket adds a delete marker.
	Version VersionID
}

// Validate checks the optional validator and version syntax without checking provider
// support.
func (o DeleteOptions) Validate() error {
	if err := o.IfMatch.Validate(); err != nil {
		return err
	}
	return o.Version.Validate()
}

// Cursor is an opaque provider continuation. Copy it only from the returned
// page; it is tied to that disk/prefix, and never grants object authorization.
type Cursor struct{ text string }

// NewCursor wraps an opaque adapter continuation token without validating it.
func NewCursor(text string) Cursor { return Cursor{text: text} }

// Token returns the opaque adapter continuation.
func (c Cursor) Token() string { return c.text }

// IsZero reports whether continuation is absent.
func (c Cursor) IsZero() bool { return c.text == "" }

// MaxPageSize is the largest ListOptions.Limit accepted.
const MaxPageSize = 1000

// MaxCursorBytes is the longest continuation Cursor accepted, in bytes.
const MaxCursorBytes = 8192

// ListOptions selects one bounded page. Delimited lists a single level below
// Prefix: objects without a further "/" after Prefix and each distinct child
// prefix ending in "/" (reported once in Page.Directories). It requires
// Capabilities.DelimitedList. Limit bounds objects and directories together.
type ListOptions struct {
	// Prefix keeps only keys that literally start with it; the zero value lists the whole disk.
	Prefix Prefix
	// Cursor is Page.Next of the previous page, used with the same disk, Prefix and Delimited; zero
	// starts at the beginning.
	Cursor Cursor
	// Limit is the required page size, from 1 to MaxPageSize; zero is refused.
	Limit int
	// Delimited reports deeper keys as Page.Directories instead of listing them; it needs
	// Capabilities.DelimitedList.
	Delimited bool
}

// Validate checks the prefix, page limit and cursor length.
func (o ListOptions) Validate() error {
	if err := o.Prefix.Validate(); err != nil {
		return err
	}
	if o.Limit < 1 || o.Limit > MaxPageSize || len(o.Cursor.text) > MaxCursorBytes {
		return newFailure(Invalid, ListOperation, NotApplicable, nil)
	}
	return nil
}

// Page is one listing page. Listed objects carry key, size, modification time
// and ETag from the provider listing. The built-in adapters leave Version
// empty; ContentType and Checksum are zero when the listing does not report
// them (S3). Use Stat for complete metadata. Skipped counts provider entries
// under the prefix that are not representable framework objects (foreign or
// unparsable keys, entries beyond the object size limit, entries without
// validators); they never fail a page.
type Page struct {
	// Objects are in ascending key order; a page may hold fewer than Limit, or none, while Next is
	// set.
	Objects []ObjectInfo
	// Directories are the child prefixes, each ending in "/", of a Delimited listing; otherwise it
	// is empty.
	Directories []Prefix
	// Skipped is how many entries were left out of this page as unusable objects. The local store
	// scans every record for each page, so it counts the same corrupt record again on later pages.
	Skipped int
	// Next continues the listing and is zero on the last page, so loop until Next.IsZero.
	Next Cursor
}

// Config bounds one disk. MaxActive and Timeout apply to metadata and write
// operations (Put, Stat, Delete, List, signing). Timeout also bounds opening a
// read stream, which takes a MaxStreams slot instead of a MaxActive slot. An
// open read stream remains open while it makes progress: StreamIdleTimeout
// cancels it only after no read progress for that long, so a slow client
// download is neither cut off by Timeout nor able to exhaust write capacity.
// Capacity waits are queued (at most min(Timeout, 5s)) and then fail as
// retryable overload (fault.Overloaded). Zero MaxStreams or StreamIdleTimeout
// selects its default.
type Config struct {
	// Visibility set to Public allows Disk.PublicURL; the zero value Private refuses it.
	Visibility Visibility
	// MaxObjectBytes caps one object, from 1 to 1<<50 (DefaultConfig: 1 GiB). Larger writes fail
	// with LimitExceeded; larger stored objects cannot be read and listings skip them.
	MaxObjectBytes int64
	// MaxActive is how many metadata, write and signing operations run at once, from 1 to 4096
	// (DefaultConfig: 32).
	MaxActive int
	// Timeout bounds each metadata, write or signing operation (a whole Put included) and the
	// opening of a read stream; above zero up to 24h (DefaultConfig: 5m).
	Timeout time.Duration
	// MaxStreams is how many read streams may be open at once, up to 16384; zero selects
	// DefaultMaxStreams.
	MaxStreams int
	// StreamIdleTimeout cancels a stream with no read progress for this long, up to 24h; zero
	// selects DefaultStreamIdleTimeout.
	StreamIdleTimeout time.Duration
}

const (
	// DefaultMaxStreams is the open stream limit used when Config.MaxStreams is zero.
	DefaultMaxStreams = 256
	// DefaultStreamIdleTimeout is the idle limit used when Config.StreamIdleTimeout is zero.
	DefaultStreamIdleTimeout = 2 * time.Minute
)

// DefaultConfig returns private visibility and default object, admission and timeout
// limits.
func DefaultConfig() Config {
	return Config{MaxObjectBytes: 1 << 30, MaxActive: 32, Timeout: 5 * time.Minute, MaxStreams: DefaultMaxStreams, StreamIdleTimeout: DefaultStreamIdleTimeout}
}

// Validate rejects invalid disk bounds while allowing zero stream settings to select
// defaults.
func (c Config) Validate() error {
	if c.Visibility > Public || c.MaxObjectBytes <= 0 || c.MaxObjectBytes > 1<<50 || c.MaxActive < 1 || c.MaxActive > 4096 || c.Timeout <= 0 || c.Timeout > 24*time.Hour || c.MaxStreams < 0 || c.MaxStreams > 16384 || c.StreamIdleTimeout < 0 || c.StreamIdleTimeout > 24*time.Hour {
		return newFailure(Invalid, OpenOperation, NotApplicable, nil)
	}
	return nil
}
func (c Config) normalized() Config {
	if c.MaxStreams == 0 {
		c.MaxStreams = DefaultMaxStreams
	}
	if c.StreamIdleTimeout == 0 {
		c.StreamIdleTimeout = DefaultStreamIdleTimeout
	}
	return c
}
