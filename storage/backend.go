package storage

import (
	"context"
	"io"
)

// Capabilities are immutable adapter guarantees. Unsupported options must fail
// before consuming a source or mutating data; no option may be silently ignored.
// Individual flags describe single options; the combination flags below make
// provider limits on combined selectors explicit. ValidatePut, ValidateRead,
// ValidateDelete and ValidateList are the shared checks for Disk and adapters.
type Capabilities struct {
	// RequiresNFCKeys restricts object keys, namespaces and listing prefixes to
	// Unicode NFC. Adapters reject other spellings; they never normalize input
	// into another object's identity. Local storage and AWS do not require NFC.
	RequiresNFCKeys bool
	// Ranges reports that reads accept ReadOptions.Range.
	Ranges bool
	// ConditionalRead reports that reads accept ReadOptions.IfMatch.
	ConditionalRead bool
	// ConditionalCreate reports that writes accept the IfAbsent condition.
	ConditionalCreate bool
	// ConditionalReplace reports that writes accept an IfMatch condition.
	ConditionalReplace bool
	// ConditionalDelete reports that deletes accept DeleteOptions.IfMatch; Disk.MoveTo needs it on
	// the source disk.
	ConditionalDelete bool
	// Versions reports that reads, deletes and signed read links accept an explicit VersionID.
	Versions bool
	// ConditionalVersionDelete permits IfMatch together with an explicit Version
	// on Delete. Providers that evaluate a delete condition against the current
	// object (AWS) leave it false: an explicit immutable Version already selects
	// exactly one object, so callers delete by Version alone.
	ConditionalVersionDelete bool
	// DelimitedList supports one-level ListOptions.Delimited listings that
	// report child prefixes as Page.Directories.
	DelimitedList bool
	// ObjectMetadata supports the optional PutOptions.Metadata fields (cache
	// and presentation headers, custom metadata, storage class, encryption key).
	ObjectMetadata bool
	// ConditionalWriteMaxBytes, when positive, requires a declared Size within
	// this bound for conditional creates/replacements. Zero adds no size limit.
	ConditionalWriteMaxBytes int64
	// ConditionalWriteMode defers this size check at startup only in rehearsal.
	ConditionalWriteMode ConditionalWriteMode
	rehearsal            Rehearsal
	rehearsalDisk        DiskID
}

// Backend implementations stream with bounded buffers and preserve cancellation.
// Put never closes its caller-owned source. A blocked uncooperative source may
// delay cancellation; capacity remains owned until the actual call exits. Open
// transfers a reader whose Close is safe concurrently with Read and interrupts
// it where supported. A reader returned alongside an error must still be closed.
//
// Each successful mutation must be fully published. Errors classify whether it
// was unchanged, applied or uncertain; adapters never blindly retry mutations.
// Complete metadata and object bytes must describe the same version. Delete is
// idempotent only when unconditional; a missing conditional target conflicts.
// List is bounded and not a transactional snapshot. Never return directories,
// upload fragments or internal metadata as objects; entries that cannot be
// represented as framework objects are skipped and counted in Page.Skipped.
// Backend lifetime is borrowed by Disk: close the Disk and wait for Done before
// closing its adapter.
type Backend interface {
	// Capabilities returns the immutable guarantees supported by this adapter.
	Capabilities() Capabilities
	// Put streams the borrowed source into a complete publication and reports its mutation
	// outcome on failure.
	Put(context.Context, ObjectKey, io.Reader, PutOptions) (ObjectInfo, error)
	// Open returns metadata and an owned reader for the selected object span; callers must
	// close any returned reader.
	Open(context.Context, ObjectKey, ReadOptions) (io.ReadCloser, ReadInfo, error)
	// Stat returns complete metadata for the selected object version.
	Stat(context.Context, ObjectKey, ReadOptions) (ObjectInfo, error)
	// Delete removes the selected object; an unconditional deletion of an absent object
	// succeeds.
	Delete(context.Context, ObjectKey, DeleteOptions) error
	// List returns a bounded page of objects and supported child prefixes, excluding
	// staging data.
	List(context.Context, ListOptions) (Page, error)
}

// ValidatePut rejects an unsupported write contract before consuming its source.
// Adapters and Disk share this check; object-size/config validation is separate.
func (c Capabilities) ValidatePut(options PutOptions) error {
	conditional := options.Condition.RequiresAbsence() || options.Condition.Match() != ""
	if options.Condition.RequiresAbsence() && !c.ConditionalCreate || options.Condition.Match() != "" && !c.ConditionalReplace {
		return newFailure(Unsupported, PutOperation, Unchanged, nil)
	}
	if conditional && c.ConditionalWriteMaxBytes > 0 {
		size, supplied := options.Size.Get()
		if !supplied || size > c.ConditionalWriteMaxBytes {
			if c.ConditionalWriteMode == RehearsalRuntime {
				return newFailure(RehearsalLimitExceeded, PutOperation, Unchanged, nil)
			}
			return newFailure(Unsupported, PutOperation, Unchanged, nil)
		}
	}
	if !options.Metadata.IsZero() && !c.ObjectMetadata {
		return newFailure(Unsupported, PutOperation, Unchanged, nil)
	}
	return nil
}

// ValidateRead rejects read selectors the adapter cannot honor exactly.
func (c Capabilities) ValidateRead(options ReadOptions) error {
	if options.Range.IsSet() && !c.Ranges || options.IfMatch != "" && !c.ConditionalRead || options.Version != "" && !c.Versions {
		return newFailure(Unsupported, OpenOperation, NotApplicable, nil)
	}
	return nil
}

// ValidateDelete rejects deletion selectors, including unsupported combinations,
// before any provider request. A version selector deletes exactly that version.
func (c Capabilities) ValidateDelete(options DeleteOptions) error {
	if options.IfMatch != "" && !c.ConditionalDelete || options.Version != "" && !c.Versions || options.IfMatch != "" && options.Version != "" && !c.ConditionalVersionDelete {
		return newFailure(Unsupported, DeleteOperation, Unchanged, nil)
	}
	return nil
}

// ValidateList rejects listing modes the adapter cannot represent.
func (c Capabilities) ValidateList(options ListOptions) error {
	if options.Delimited && !c.DelimitedList {
		return newFailure(Unsupported, ListOperation, NotApplicable, nil)
	}
	return nil
}
