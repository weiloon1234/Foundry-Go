package storage

import (
	"bytes"
	"context"
	"io"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/internal/atomicfile"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/regularfile"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

const (
	// readBytesReserve bounds what ReadBytes allocates before any byte arrives.
	readBytesReserve = 64 << 20
	// readBytesPiece bounds one read of ReadBytes. StreamIdleTimeout sees progress
	// only when a read returns, and a provider may fill all the room that it gets.
	readBytesPiece = 256 << 10
)

// ReadBytes is an explicitly bounded in-memory convenience. For large objects,
// use Open. It closes its reader on success and failure and returns no partial
// bytes. maximum applies to the requested span, not the complete object.
func (d *Disk) ReadBytes(ctx context.Context, key ObjectKey, maximum int64, options ReadOptions) ([]byte, ReadInfo, error) {
	if err := d.Validate(); err != nil {
		return nil, ReadInfo{}, err
	}
	if maximum < 0 || maximum > d.config.MaxObjectBytes {
		return nil, ReadInfo{}, newFailure(Invalid, OpenOperation, NotApplicable, nil)
	}
	body, info, err := d.Open(ctx, key, options)
	if err != nil {
		return nil, ReadInfo{}, err
	}
	if info.Length > maximum {
		return nil, ReadInfo{}, newFailure(LimitExceeded, OpenOperation, NotApplicable, closeBody(body))
	}
	data, readErr := readBytes(piecewise{io.LimitReader(body, maximum+1)}, info.Length)
	err = safeerror.Join("operation failed", readErr, closeBody(body))
	if err != nil {
		return nil, ReadInfo{}, finish(OpenOperation, ctx, err, NotApplicable)
	}
	if int64(len(data)) != info.Length {
		return nil, ReadInfo{}, newFailure(IntegrityFailed, OpenOperation, NotApplicable, nil)
	}
	return data, info, nil
}

// readBytes reads body to its end. The disk has validated length, so that one
// allocation can hold the bytes; growing would copy them several times.
func readBytes(body io.Reader, length int64) ([]byte, error) {
	if length > readBytesReserve {
		return io.ReadAll(body)
	}
	// ReadFrom needs MinRead free bytes to see the end without growing.
	data := bytes.NewBuffer(make([]byte, 0, length+bytes.MinRead))
	_, err := data.ReadFrom(body)
	return data.Bytes(), err
}

type piecewise struct{ io.Reader }

// Read implements io.Reader. It asks for at most readBytesPiece bytes at once.
func (r piecewise) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(len(p), readBytesPiece)])
}

// PutFile opens a trusted application-selected regular file and delegates to Put.
// It never interprets an object key or client upload filename as a filesystem path.
// The caller's file is not removed or modified. Concurrent file changes can fail
// the exact length or optional checksum check; take a snapshot when required.
func (d *Disk) PutFile(ctx context.Context, key ObjectKey, path string, options PutOptions) (StoredObject, error) {
	if err := d.Validate(); err != nil {
		return StoredObject{}, err
	}
	if err := key.Validate(); err != nil {
		return StoredObject{}, err
	}
	if err := options.Validate(d.config.MaxObjectBytes); err != nil {
		return StoredObject{}, err
	}
	if ctx == nil {
		return StoredObject{}, newFailure(Invalid, PutOperation, Unchanged, nil)
	}
	if err := ctx.Err(); err != nil {
		return StoredObject{}, newFailure(Unavailable, PutOperation, Unchanged, err)
	}
	// A FIFO without a writer would block an ordinary open and ignore ctx.
	file, err := regularfile.Open(path)
	if err == regularfile.ErrSpecial {
		return StoredObject{}, newFailure(Invalid, PutOperation, Unchanged, err)
	}
	if err != nil {
		return StoredObject{}, newFailure(Unavailable, PutOperation, Unchanged, err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = newFailure(Invalid, PutOperation, Unchanged, nil)
	}
	if err == nil {
		if size, supplied := options.Size.Get(); supplied && size != info.Size() {
			err = newFailure(Invalid, PutOperation, Unchanged, nil)
		}
	}
	if err != nil {
		return StoredObject{}, newFailure(Invalid, PutOperation, Unchanged, safeerror.Join("operation failed", err, file.Close()))
	}
	options.Size = value.Set(info.Size())
	result, err := d.Put(ctx, key, file, options)
	cleanup := file.Close()
	if cleanup != nil {
		if err == nil {
			err = newFailure(Unavailable, PutOperation, Applied, cleanup)
		} else {
			err = joinCleanup(PutOperation, err, cleanup)
		}
	}
	if err != nil {
		return StoredObject{}, err
	}
	return result, nil
}

// SaveFile reads an object, or options.Range of it, into the local file path. The
// file appears under its name only after every byte was read, checked and synced. A
// complete object is checked against its length and, when the disk knows one, its
// checksum; a range against its length. On a failure an existing file at path keeps its
// content. path is a trusted application path, never a client filename; its folder must
// exist, and path must name a new or an existing regular file. The file gets mode 0600.
// A killed process can leave a hidden .foundry-save-* file in the folder.
func (d *Disk) SaveFile(ctx context.Context, key ObjectKey, path string, options ReadOptions) (ReadInfo, error) {
	body, info, err := d.Open(ctx, key, options)
	if err != nil {
		return ReadInfo{}, err
	}
	if err := atomicfile.Save(path, body); err != nil {
		return ReadInfo{}, err
	}
	return info, nil
}

// CopyOptions reads one complete source version and publishes a destination.
// Destination metadata defaults to the source's media type, exact size and
// available checksum. Conditions remain explicit. Copies between disks sharing
// one ServerCopier adapter run inside the provider unless the copy needs the
// streamed path; all other copies stream with the adapters' bounded buffers.
// Neither buffers the entire object.
type CopyOptions struct {
	// Source selects what is read. A Range is refused; MoveTo also refuses a Version and pins the
	// ETag it finds.
	Source ReadOptions
	// Destination sets the write. An empty ContentType and unset Size and Checksum come from the
	// source. Destination.Metadata is written; the source's metadata is not copied.
	Destination PutOptions
}

// ServerCopier copies within one adapter without streaming bytes through this
// process (for example S3 CopyObject or a managed local file copy). It
// honors the same source pins, destination condition and declared
// size/checksum as a streamed copy, and writes the metadata a streamed copy
// writes: the destination's content type (the source's by default), the
// source's recorded full checksum and options.Destination.Metadata, never other
// source metadata such as cache or custom headers.
// A source larger than maximum (the smaller of both disks' MaxObjectBytes)
// fails with LimitExceeded and an Unchanged outcome before any mutation. When a
// request needs the streamed path, it returns Unsupported with an Unchanged
// outcome before any provider mutation.
type ServerCopier interface {
	// Copy publishes a complete destination within the adapter using the supplied
	// selectors and size bound.
	Copy(ctx context.Context, source, target ObjectKey, options CopyOptions, maximum int64) (ObjectInfo, error)
}

// CopyTo copies this disk's source to destination without deleting the source.
// A same-adapter copy uses ServerCopier when available and holds one operation
// slot on each disk. A streamed copy holds a read stream on the source disk and
// an operation slot on the destination. Source close failures after a
// successful publication report Applied. The returned object is zero on any
// failure; reconcile uncertain writes by key. A copy of an object onto itself
// fails with Invalid and Unchanged, before any I/O: the same disk and key, or two
// disks whose adapters implement ObjectLocator and report the same object
// address (for example one managed local directory opened through a symlink).
func (d *Disk) CopyTo(ctx context.Context, source ObjectKey, destination *Disk, target ObjectKey, options CopyOptions) (StoredObject, error) {
	if err := d.Validate(); err != nil {
		return StoredObject{}, err
	}
	if err := destination.Validate(); err != nil {
		return StoredObject{}, err
	}
	if err := source.Validate(); err != nil {
		return StoredObject{}, err
	}
	if err := target.Validate(); err != nil {
		return StoredObject{}, err
	}
	if options.Source.Range.IsSet() || d == destination && source == target {
		return StoredObject{}, newFailure(Invalid, CopyOperation, Unchanged, nil)
	}
	if same, err := d.sameObject(ctx, CopyOperation, source, destination, target); err != nil {
		return StoredObject{}, err
	} else if same {
		return StoredObject{}, newFailure(Invalid, CopyOperation, Unchanged, nil)
	}
	if err := options.Destination.Validate(destination.config.MaxObjectBytes); err != nil {
		return StoredObject{}, err
	}
	if copier, ok := d.backend.(ServerCopier); ok && sameBackend(d.backend, destination.backend) {
		result, err := d.serverCopy(ctx, copier, source, destination, target, options)
		if err != errServerCopyDeclined {
			return result, err
		}
	}
	body, info, err := d.Open(ctx, source, options.Source)
	if err != nil {
		return StoredObject{}, err
	}
	write := options.Destination
	if write.ContentType == "" {
		write.ContentType = info.Object.ContentType
	}
	if size, supplied := write.Size.Get(); supplied && size != info.Length {
		return StoredObject{}, newFailure(Invalid, CopyOperation, Unchanged, closeBody(body))
	}
	write.Size = value.Set(info.Length)
	if !write.Checksum.IsSet() {
		write.Checksum = info.Object.Checksum
	}
	result, err := destination.Put(ctx, target, body, write)
	cleanup := closeBody(body)
	if cleanup != nil {
		if err == nil {
			err = newFailure(Unavailable, CopyOperation, Applied, cleanup)
		} else {
			err = joinCleanup(CopyOperation, err, cleanup)
		}
	}
	if err != nil {
		return StoredObject{}, err
	}
	return result, nil
}

var errServerCopyDeclined = newFailure(Unsupported, CopyOperation, Unchanged, nil)

func sameBackend(a, b Backend) bool {
	if a == nil || b == nil {
		return false
	}
	first, second := reflect.TypeOf(a), reflect.TypeOf(b)
	return first == second && first.Comparable() && a == b
}

// serverCopy runs a provider-side copy. An adapter that declines before any
// mutation (Unsupported, Unchanged) returns errServerCopyDeclined so CopyTo
// can stream instead; every other failure keeps its established outcome.
func (d *Disk) serverCopy(ctx context.Context, copier ServerCopier, source ObjectKey, destination *Disk, target ObjectKey, options CopyOptions) (StoredObject, error) {
	if err := d.readOptions(options.Source); err != nil {
		return StoredObject{}, err
	}
	// A size-bounded conditional write needs the exact size. Without a declared
	// one, only the streamed path can supply it from the opened source.
	conditional := options.Destination.Condition.RequiresAbsence() || options.Destination.Condition.Match() != ""
	if conditional && destination.capabilities.ConditionalWriteMaxBytes > 0 && !options.Destination.Size.IsSet() {
		return StoredObject{}, errServerCopyDeclined
	}
	if err := destination.writeOptions(options.Destination); err != nil {
		return StoredObject{}, err
	}
	options.Destination.Metadata = options.Destination.Metadata.Clone()
	op, release, err := d.begin(ctx, CopyOperation)
	if err != nil {
		return StoredObject{}, err
	}
	defer release()
	if destination != d {
		var releaseTarget func()
		op, releaseTarget, err = destination.begin(op, CopyOperation)
		if err != nil {
			return StoredObject{}, err
		}
		defer releaseTarget()
	}
	var info ObjectInfo
	// Neither disk may hold an object beyond its limit, and the provider must
	// check that before it publishes anything.
	maximum := min(d.config.MaxObjectBytes, destination.config.MaxObjectBytes)
	err = callback.Isolated("storage server copy", func() error { var err error; info, err = copier.Copy(op, source, target, options, maximum); return err })
	var declined *Error
	if err != nil && op.Err() == nil && callback.ErrorAs(err, &declined) && declined.Code() == Unsupported && declined.Outcome() == Unchanged {
		return StoredObject{}, errServerCopyDeclined
	}
	if err == nil {
		if info.Size > maximum {
			err = newFailure(IntegrityFailed, CopyOperation, Applied, nil)
		} else if e := destination.validateInfo(target, info); e != nil {
			err = newFailure(IntegrityFailed, CopyOperation, Applied, e)
		} else if expected, present := options.Destination.Size.Get(); present && info.Size != expected {
			err = newFailure(IntegrityFailed, CopyOperation, Applied, nil)
		} else if expected, present := options.Destination.Checksum.Get(); present {
			if actual, available := info.Checksum.Get(); !available || actual != expected {
				err = newFailure(IntegrityFailed, CopyOperation, Applied, nil)
			}
		}
	}
	if err = finish(CopyOperation, op, err, Applied); err != nil {
		return StoredObject{}, err
	}
	return StoredObject{Disk: destination.id, Object: info}, nil
}

// MoveResult records the two separately committed effects. A failed move can
// retain a complete Destination. SourceOutcome distinguishes a preserved source
// from an applied or uncertain deletion. Never automatically compensate by
// deleting Destination: another writer might already have replaced it.
type MoveResult struct {
	Destination        value.Optional[StoredObject]
	DestinationOutcome Outcome
	SourceOutcome      Outcome
}

// MoveTo is copy-then-conditional-delete, not an atomic rename. It pins the
// source with its ETag and preserves replacements with a different validator. Adapters
// without conditional read/delete are rejected before writing the destination.
// Both adapters must expose ObjectLocator. The move rejects matching object
// addresses. Across different S3 store identities, the same bucket and physical
// key require a destination read before writing. Matching ETags, sizes and
// modification times also cause the move to be refused.
func (d *Disk) MoveTo(ctx context.Context, source ObjectKey, destination *Disk, target ObjectKey, options CopyOptions) (MoveResult, error) {
	result := MoveResult{DestinationOutcome: Unchanged, SourceOutcome: Unchanged}
	if err := d.Validate(); err != nil {
		return result, err
	}
	if err := destination.Validate(); err != nil {
		return result, err
	}
	if options.Source.Range.IsSet() || options.Source.Version != "" {
		return result, newFailure(Invalid, MoveOperation, Unchanged, nil)
	}
	if !d.capabilities.ConditionalRead || !d.capabilities.ConditionalDelete {
		return result, newFailure(Unsupported, MoveOperation, Unchanged, nil)
	}
	sourceAddress, err := d.address(ctx, MoveOperation, source)
	if err != nil {
		return result, err
	}
	targetAddress, err := destination.address(ctx, MoveOperation, target)
	if err != nil {
		return result, err
	}
	if sourceAddress == targetAddress {
		return result, newFailure(Invalid, MoveOperation, Unchanged, nil)
	}
	info, err := d.Stat(ctx, source, options.Source)
	if err != nil {
		return result, err
	}
	if info.ETag == "" {
		return result, newFailure(Unsupported, MoveOperation, Unchanged, nil)
	}
	if sourceAddress.couldAlias(targetAddress) {
		existing, present, err := destination.statIfPresent(ctx, target)
		if err != nil {
			return result, err
		}
		if present && existing.ETag == info.ETag && existing.Size == info.Size && existing.Modified.UTC().Equal(info.Modified.UTC()) {
			return result, newFailure(Invalid, MoveOperation, Unchanged, nil)
		}
	}
	options.Source.IfMatch = info.ETag
	copied, err := d.CopyTo(ctx, source, destination, target, options)
	if err != nil {
		result.DestinationOutcome = mutationOutcome(err)
		return result, err
	}
	result.Destination = value.Set(copied)
	result.DestinationOutcome = Applied
	err = d.Delete(ctx, source, DeleteOptions{IfMatch: info.ETag})
	if err != nil {
		result.SourceOutcome = mutationOutcome(err)
		return result, err
	}
	result.SourceOutcome = Applied
	return result, nil
}

func mutationOutcome(err error) Outcome {
	var failure *Error
	if callback.ErrorAs(err, &failure) {
		if failure.Outcome() == NotApplicable {
			return Unchanged
		}
		return failure.Outcome()
	}
	return Unknown
}
func joinCleanup(op Operation, primary, cleanup error) error {
	code, outcome := Unavailable, mutationOutcome(primary)
	var prior *Error
	if callback.ErrorAs(primary, &prior) {
		code = prior.Code()
	}
	result := Failure(code, op, outcome, safeerror.Join("operation failed", primary, cleanup))
	if prior != nil {
		if id, ok := prior.Cleanup().Get(); ok {
			result = result.WithCleanup(id)
		}
	}
	if prior != nil {
		return safeerror.Retain(primary, result)
	}
	return ownFailure(result)
}
