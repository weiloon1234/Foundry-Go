package attachments

import "time"

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"io"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/imaging"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

const (
	// MaxVariants bounds declared variants per collection.
	MaxVariants = 8
	// maxVariantIntents bounds unresolved variant journal rows per original.
	maxVariantIntents = 64
	// This Uncertain row has been fenced and can only be deleted. It cannot
	// enter Cleanup because that journal state requires an ETag.
	variantCleanupWithoutETag = "cleanup_without_etag"
)

// VariantName is a stable semantic identifier stored with each derived file.
type VariantName string

// Validate rejects invalid or excessive semantic variant identifiers.
func (n VariantName) Validate() error {
	if len(n) > 64 || !identifier.Semantic(string(n)) {
		return invalid()
	}
	return nil
}

// Variant declares a named derived image, for example a thumbnail or preview.
// It is generated from each ready original with an imaging plan and stored
// beside it; the original is never changed. Declare it once and reuse the
// same value in collection policies and link helpers.
type Variant struct {
	name VariantName
	plan imaging.Plan
}

// DefineVariant creates a named image-plan declaration; validation is deferred.
func DefineVariant(name VariantName, plan imaging.Plan) Variant {
	return Variant{name: name, plan: plan}
}

// Name returns the declared variant identifier.
func (v Variant) Name() VariantName { return v.name }

// Validate checks the variant name and image plan without checking engine capabilities.
func (v Variant) Validate() error {
	if err := v.name.Validate(); err != nil {
		return err
	}
	return v.plan.Validate()
}

// Format writes a label without exposing the prepared image plan.
func (Variant) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("attachment variant declaration")) }

// VariantInfo describes one generated variant of a loaded attachment.
type VariantInfo struct {
	Name          VariantName
	MediaType     storage.MediaType
	Size          int64
	Width, Height int
}

// VariantUnavailable reports a declared variant that has not been generated
// (yet) for an attachment, for example while its job is queued. It matches
// fault.Missing.
var VariantUnavailable = safeerror.Sentinel(fault.Missing, "attachment variant is not available")

type storedVariant struct {
	info    VariantInfo
	disk    storage.DiskID
	key     storage.ObjectKey
	etag    storage.ETag
	version storage.VersionID
}

// Variants returns the attachment's generated variants, ordered by name.
func (f File[M]) Variants() []VariantInfo {
	result := make([]VariantInfo, len(f.variants))
	for i, stored := range f.variants {
		result[i] = stored.info
	}
	return result
}

// Variant reports whether the declared variant has been generated.
func (f File[M]) Variant(variant Variant) (VariantInfo, bool) {
	for _, stored := range f.variants {
		if stored.info.Name == variant.name {
			return stored.info, true
		}
	}
	return VariantInfo{}, false
}

func (p Policy) validateVariants() error {
	if len(p.Variants) == 0 {
		return nil
	}
	if len(p.Variants) > MaxVariants || p.AnyMedia {
		return invalid()
	}
	if !p.Image.IsSet() {
		for _, media := range p.Accepted {
			if !decodableImage(media) {
				return invalid()
			}
		}
	}
	seen := make(map[VariantName]bool, len(p.Variants))
	for _, variant := range p.Variants {
		if err := variant.Validate(); err != nil {
			return err
		}
		if seen[variant.name] {
			return invalid()
		}
		seen[variant.name] = true
	}
	return nil
}

// Image media declarations are validated here; the injected engine's actual
// capabilities are checked when its manager is constructed.
func decodableImage(media storage.MediaType) bool {
	_, err := imaging.ParseMediaType(string(media))
	return err == nil
}

func (p Policy) variant(name VariantName) (Variant, bool) {
	for _, variant := range p.Variants {
		if variant.name == name {
			return variant, true
		}
	}
	return Variant{}, false
}

func variantKey(scope string, id model.ID[store.Variant]) (storage.ObjectKey, error) {
	return storage.ParseKey(objectPrefix + scope + "/variants/" + id.String())
}

func validVariantKey(scope string, id model.ID[store.Variant], key string) bool {
	expected, err := variantKey(scope, id)
	return err == nil && expected.String() == key
}

// validateVariant treats a variant row as a checked persistence boundary
// against its original's scope and disk before any storage effect.
func (m *Manager) validateVariant(row store.Variant, original store.File) error {
	if row.ID.IsZero() || row.FileID != original.ID || row.Disk != original.Disk || row.WriterID.IsZero() || VariantName(row.Name).Validate() != nil || VariantState(row.State).Validate() != nil {
		return invalid()
	}
	if !validVariantKey(original.Scope, row.ID, row.ObjectKey) {
		return invalid()
	}
	if row.Size < 0 || row.Size > MaxBufferedBytes || row.Width < 0 || row.Height < 0 || row.Width > 65535 || row.Height > 65535 {
		return invalid()
	}
	if storage.MediaType(row.ContentType).Validate() != nil || storage.ETag(row.ETag).Validate() != nil || storage.VersionID(row.ObjectVersion).Validate() != nil {
		return invalid()
	}
	digest, err := storage.ParseSHA256(row.Digest)
	if err != nil || digest.String() != row.Digest {
		return invalid()
	}
	if (row.State == string(VariantReady) || row.State == string(VariantCleanup)) && row.ETag == "" {
		return invalid()
	}
	return nil
}

// VariantState is the persisted journal state of one derived file.
type VariantState string

const (
	// VariantWriting is recorded before the derived object is stored and lasts until publication or a recorded failure.
	VariantWriting VariantState = "writing"
	// VariantReady is the published file of its variant name, the only state loaded attachments report.
	VariantReady VariantState = "ready"
	// VariantCleanup means the variant was replaced, superseded or retired and its object still has to be deleted.
	VariantCleanup VariantState = "cleanup"
	// VariantCleaned is final: the object was deleted or never stored.
	VariantCleaned VariantState = "cleaned"
	// VariantUncertain means the storage write's outcome is unknown, or settlement is inspecting it. ReconcilePending
	// resolves it.
	VariantUncertain VariantState = "uncertain"
)

// Validate rejects an unrecognized persisted variant state.
func (s VariantState) Validate() error {
	switch s {
	case VariantWriting, VariantReady, VariantCleanup, VariantCleaned, VariantUncertain:
		return nil
	}
	return invalid()
}

func (m *Manager) registrationOf(row store.File) (Registration, error) {
	for _, registration := range m.collections {
		if registration.name == Name(row.Collection) && string(registration.owner) == row.Owner {
			return registration, nil
		}
	}
	return Registration{}, invalid()
}
func (m *Manager) markVariantWriting(id model.ID[store.Variant]) func() {
	m.mu.Lock()
	m.variantWriting[id] = true
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.variantWriting, id)
		m.mu.Unlock()
	}
}
func (m *Manager) isVariantWriting(id model.ID[store.Variant]) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.variantWriting[id]
}

// GenerateVariants derives every declared variant still missing for one ready
// attachment. It is idempotent and is the handler of the variant job; an
// original that is no longer ready has nothing to generate.
func (m *Manager) GenerateVariants(ctx context.Context, id OperationID) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if id.IsZero() {
		return invalid()
	}
	return m.calls.Run(ctx, "attachment variant generation", func(ctx context.Context) error {
		return m.generate(ctx, fileID(id), false)
	})
}

// generate derives variants of one ready original. With replace every
// declared variant is regenerated; otherwise only those without a ready file.
func (m *Manager) generate(ctx context.Context, id model.ID[store.File], replace bool) error {
	original, variants, err := m.variantSource(ctx, id, replace)
	if err != nil || len(variants) == 0 {
		return err
	}
	data, err := m.readOriginal(ctx, original)
	if err != nil {
		return err
	}
	var failures error
	var staged []stagedVariant
	for _, variant := range variants {
		if err := ctx.Err(); err != nil {
			failures = joinFailures(failures, err)
			break
		}
		output, err := m.produceVariant(ctx, original, variant, data)
		failures = joinFailures(failures, err)
		if output.release == nil {
			continue
		}
		defer output.release()
		if replace {
			staged = append(staged, output)
		} else {
			failures = joinFailures(failures, m.finishVariants(ctx, original, []stagedVariant{output}, false, false))
		}
	}
	if len(staged) != 0 {
		failures = joinFailures(failures, m.finishVariants(ctx, original, staged, true, failures != nil || len(staged) != len(variants)))
	}
	return failures
}

type stagedVariant struct {
	id      model.ID[store.Variant]
	object  storage.ObjectInfo
	release func()
}

func (m *Manager) finishVariants(ctx context.Context, original store.File, staged []stagedVariant, replace, discard bool) error {
	ctx, cancel := m.cleanupContext(ctx)
	defer cancel()
	retired, err := m.publishVariants(ctx, original.ID, staged, replace, discard)
	if err != nil {
		if transactionOutcome(err) == database.Unknown {
			unknown := &VariantPublicationUnknown{operation: operationID(original.ID), cause: err}
			return safeerror.Owned(unknown.Error(), unknown)
		}
		disk, diskErr := m.disks.Disk(storage.DiskID(original.Disk))
		if diskErr != nil {
			return joinFailures(err, diskErr)
		}
		// Discard only rows that still belong to this writer and never reached Ready.
		for _, output := range staged {
			cleanup, stop := m.cleanupContext(ctx)
			discarded, discardErr := m.publishVariants(cleanup, original.ID, []stagedVariant{output}, false, true)
			if len(discarded) == 1 && discardErr == nil {
				_, discardErr = m.cleanupVariant(cleanup, output.id)
			} else {
				discardErr = joinFailures(discardErr, m.fenceVariant(cleanup, original, output.id, disk, output.object.Key, output.object.Version))
			}
			stop()
			err = joinFailures(err, discardErr)
		}
		return err
	}
	for _, id := range retired {
		_, cleanupErr := m.cleanupVariant(ctx, id)
		if !replace || discard {
			err = joinFailures(err, cleanupErr)
		}
		// A committed replacement is complete. Failed retirement cleanup stays
		// journaled for ReconcilePending.
	}
	return err
}

func (m *Manager) variantSource(ctx context.Context, id model.ID[store.File], replace bool) (store.File, []Variant, error) {
	var original store.File
	var selected []Variant
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		var err error
		original, err = orm.Require(ctx, tx, store.Files.Query().Where(orm.Eq(store.Files.Key(), id)))
		if err != nil {
			return err
		}
		if original.State != string(Ready) {
			return nil
		}
		if _, err := m.validateRow(original); err != nil {
			return err
		}
		registration, err := m.registrationOf(original)
		if err != nil {
			return err
		}
		selected = slices.Clone(registration.policy.Variants)
		if replace || len(selected) == 0 {
			return nil
		}
		v := store.Variants
		declared := make([]string, len(selected))
		for i, variant := range selected {
			declared[i] = string(variant.name)
		}
		// Only declared names: ready rows of retired names must not use the limit.
		names, err := rows.Read(rows.SelectValue(store.Variants.Query().Where(orm.Eq(v.FileID, id), orm.Eq(v.State, string(VariantReady)), orm.In(v.Name, declared...)).Limit(MaxVariants*2), v.Name)).All(ctx, tx)
		if err != nil {
			return err
		}
		selected = slices.DeleteFunc(selected, func(variant Variant) bool { return slices.Contains(names, string(variant.name)) })
		return nil
	})
	return original, selected, err
}

// readOriginal reads the pinned original and verifies its length and digest.
func (m *Manager) readOriginal(ctx context.Context, original store.File) ([]byte, error) {
	if err := m.image.Validate(); err != nil {
		return nil, err
	}
	maximum := min(MaxBufferedBytes, m.image.Limits().InputBytes)
	if original.Size < 0 || original.Size > maximum {
		return nil, storageFailure(storage.LimitExceeded, storage.OpenOperation, storage.NotApplicable, nil)
	}
	disk, err := m.disks.Disk(storage.DiskID(original.Disk))
	if err != nil {
		return nil, err
	}
	key, err := storage.ParseKey(original.ObjectKey)
	if err != nil {
		return nil, err
	}
	digest, err := storage.ParseSHA256(original.Digest)
	if err != nil {
		return nil, err
	}
	data, info, err := disk.ReadBytes(ctx, key, maximum, storage.ReadOptions{IfMatch: storage.ETag(original.ETag), Version: storage.VersionID(original.ObjectVersion)})
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != original.Size || !diskVerified(info, digest) && storage.SHA256(sha256.Sum256(data)) != digest {
		return nil, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, nil)
	}
	return data, nil
}

var errOriginalSuperseded = safeerror.NewFault(fault.Conflict, "attachment original is no longer ready")

// produceVariant writes a derived file under its own intent. Its caller holds
// the writer admission until it publishes or discards the acknowledged object.
func (m *Manager) produceVariant(ctx context.Context, original store.File, variant Variant, data []byte) (output stagedVariant, _ error) {
	image, err := m.image.ProcessBytes(ctx, data, variant.plan)
	if err != nil {
		return stagedVariant{}, err
	}
	if image.Size() > MaxBufferedBytes {
		return stagedVariant{}, storageFailure(storage.LimitExceeded, storage.PutOperation, storage.Unchanged, nil)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, image.Reader()); err != nil {
		return stagedVariant{}, err
	}
	var digest storage.SHA256
	copy(digest[:], hash.Sum(nil))
	id, err := model.NewIDAt[store.Variant](time.Now())
	if err != nil {
		return stagedVariant{}, err
	}
	key, err := variantKey(original.Scope, id)
	if err != nil {
		return stagedVariant{}, err
	}
	release := m.markVariantWriting(id)
	defer func() {
		if output.release == nil {
			release()
		}
	}()
	info := image.Info()
	media := storage.MediaType(info.Format.MediaType())
	if err := m.stageVariant(ctx, original, id, variant.name, key, media, image.Size(), digest, info); err != nil {
		if callback.ErrorIs(err, errOriginalSuperseded) {
			return stagedVariant{}, nil
		}
		return stagedVariant{}, err
	}
	disk, err := m.disks.Disk(storage.DiskID(original.Disk))
	if err != nil {
		return stagedVariant{}, err
	}
	stored, putErr := disk.Put(ctx, key, image.Reader(), storage.PutOptions{ContentType: media, Size: value.Set(image.Size()), Checksum: value.Set(digest), Condition: storage.IfAbsent()})
	if putErr == nil && stored.Object.ETag == "" {
		putErr = storageFailure(storage.IntegrityFailed, storage.PutOperation, storage.Applied, nil)
	}
	if putErr != nil {
		journalErr := m.recordVariantFailure(ctx, id, stored.Object.Version, putErr)
		if journalErr != nil {
			journalErr = joinFailures(journalErr, m.fenceVariant(ctx, original, id, disk, key, stored.Object.Version))
		}
		return stagedVariant{}, joinFailures(putErr, journalErr)
	}
	return stagedVariant{id: id, object: stored.Object, release: release}, nil
}

func (m *Manager) stageVariant(ctx context.Context, original store.File, id model.ID[store.Variant], name VariantName, key storage.ObjectKey, media storage.MediaType, size int64, digest storage.SHA256, info imaging.Info) error {
	return m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		current, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), original.ID)))
		if err != nil {
			return err
		}
		if current.State != string(Ready) || current.ETag != original.ETag || current.ObjectVersion != original.ObjectVersion {
			return errOriginalSuperseded
		}
		v := store.Variants
		count, err := orm.Count(ctx, tx, store.Variants.Query().Where(orm.Eq(v.FileID, original.ID), orm.Ne(v.State, string(VariantCleaned))))
		if err != nil {
			return err
		}
		if count >= maxVariantIntents {
			return attachmentFailure(fault.Conflict, "attachment has too many unresolved variant intents")
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		_, err = orm.Insert(ctx, tx, store.Variants.Table, orm.Set(store.Variants.ID, id), orm.Set(store.Variants.FileID, original.ID), orm.Set(store.Variants.Name, string(name)), orm.Set(store.Variants.Disk, original.Disk), orm.Set(store.Variants.ObjectKey, key.String()), orm.Set(store.Variants.ContentType, string(media)), orm.Set(store.Variants.Size, size), orm.Set(store.Variants.Digest, digest.String()), orm.Set(store.Variants.ETag, ""), orm.Set(store.Variants.ObjectVersion, ""), orm.Set(store.Variants.Width, int32(info.Width)), orm.Set(store.Variants.Height, int32(info.Height)), orm.Set(store.Variants.State, string(VariantWriting)), orm.Set(store.Variants.WriterID, m.writer), orm.Set(store.Variants.Attempts, 0), orm.Set(store.Variants.LastFailure, ""), orm.Set(store.Variants.CreatedAt, now), orm.Set(store.Variants.UpdatedAt, now))
		return err
	})
}

// recordVariantFailure mirrors original uploads: only an explicit Unchanged
// result proves nothing was published; everything else awaits settlement.
func (m *Manager) recordVariantFailure(ctx context.Context, id model.ID[store.Variant], version storage.VersionID, cause error) error {
	next := VariantUncertain
	if storageUnchanged(cause) {
		next = VariantCleaned
	}
	cleanupCtx, cancel := m.cleanupContext(ctx)
	defer cancel()
	return m.store.Write(cleanupCtx, func(ctx context.Context, tx *database.Tx) error {
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Variants.Query()).Where(orm.Eq(store.Variants.Key(), id)))
		if err != nil {
			return err
		}
		if row.WriterID != m.writer || row.State != string(VariantWriting) {
			return invalid()
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		_, err = orm.Update(ctx, tx, store.Variants.Query(), store.Variants.Key(), id, orm.Set(store.Variants.State, string(next)), orm.Set(store.Variants.LastFailure, "upload_failed"), orm.Set(store.Variants.ObjectVersion, string(version)), orm.Set(store.Variants.UpdatedAt, now))
		return err
	})
}

// publishVariants commits a replacement set together. A missing-only writer
// rechecks the ready rows while holding the original's publication lock.
func (m *Manager) publishVariants(ctx context.Context, fileID model.ID[store.File], staged []stagedVariant, replace, discard bool) ([]model.ID[store.Variant], error) {
	var retired []model.ID[store.Variant]
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		original, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), fileID)))
		if err != nil {
			return err
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		v := store.Variants
		for _, output := range staged {
			id, object := output.id, output.object
			row, err := orm.RequireLocked(ctx, tx, orm.Lock(v.Query()).Where(orm.Eq(v.Key(), id)))
			if err != nil {
				return err
			}
			if err := m.validateVariant(row, original); err != nil {
				return err
			}
			if discard && (row.State != string(VariantWriting) || row.WriterID != m.writer) {
				continue
			}
			checksum, ok := object.Checksum.Get()
			if row.State != string(VariantWriting) || row.WriterID != m.writer || row.ObjectKey != object.Key.String() || row.Size != object.Size || !ok || checksum.String() != row.Digest {
				return invalid()
			}
			pinned := []orm.Assignment[store.Variant]{orm.Set(v.ETag, string(object.ETag)), orm.Set(v.ObjectVersion, string(object.Version)), orm.Set(v.UpdatedAt, now)}
			state := VariantCleanup
			if original.State != string(Ready) {
				pinned = append(pinned, orm.Set(v.LastFailure, "original_superseded"))
			}
			if original.State == string(Ready) && !discard {
				previous, err := orm.AllLocked(ctx, tx, orm.Lock(v.Query().Where(orm.Eq(v.FileID, fileID), orm.Eq(v.Name, row.Name), orm.Eq(v.State, string(VariantReady)))))
				if err != nil {
					return err
				}
				if replace || len(previous) == 0 {
					state = VariantReady
					for _, old := range previous {
						if _, err := orm.Update(ctx, tx, v.Query(), v.Key(), old.ID, orm.Set(v.State, string(VariantCleanup)), orm.Set(v.UpdatedAt, now)); err != nil {
							return err
						}
						retired = append(retired, old.ID)
					}
				}
			}
			if _, err := orm.Update(ctx, tx, v.Query(), v.Key(), id, append(pinned, orm.Set(v.State, string(state)))...); err != nil {
				return err
			}
			if state == VariantCleanup {
				retired = append(retired, id)
			}
		}
		return nil
	})
	return retired, err
}

// retireVariants moves an original's ready variants to cleanup inside the
// caller's transaction and returns every variant that still needs settlement.
func (m *Manager) retireVariants(ctx context.Context, tx *database.Tx, fileID model.ID[store.File]) ([]model.ID[store.Variant], error) {
	v := store.Variants
	rows, err := orm.AllLocked(ctx, tx, orm.Lock(store.Variants.Query().Where(orm.Eq(v.FileID, fileID), orm.Ne(v.State, string(VariantCleaned))).OrderBy(orm.Asc(v.ID)).Limit(maxVariantIntents)))
	if err != nil {
		return nil, err
	}
	now, err := m.store.Now()
	if err != nil {
		return nil, err
	}
	ids := make([]model.ID[store.Variant], 0, len(rows))
	for _, row := range rows {
		if row.State == string(VariantReady) {
			if _, err := orm.Update(ctx, tx, store.Variants.Query(), store.Variants.Key(), row.ID, orm.Set(store.Variants.State, string(VariantCleanup)), orm.Set(store.Variants.UpdatedAt, now)); err != nil {
				return nil, err
			}
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}

// cleanupVariantsOf retires and deletes every derived file of an original
// that is leaving ready ownership. It reports pending work during grace or failure.
func (m *Manager) cleanupVariantsOf(ctx context.Context, fileID model.ID[store.File]) (bool, error) {
	var ids []model.ID[store.Variant]
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		var err error
		ids, err = m.retireVariants(ctx, tx, fileID)
		return err
	})
	if err != nil {
		return true, err
	}
	var failures error
	pending := false
	for _, id := range ids {
		waiting, err := m.cleanupVariant(ctx, id)
		pending = pending || waiting
		failures = joinFailures(failures, err)
	}
	return pending, failures
}

// cleanupVariant deletes exactly the pinned object of a retired variant and
// journals the result. It reports whether cleanup is still pending.
// Confirmed absence is success; grace waiting does not count as an attempt.
func (m *Manager) cleanupVariant(ctx context.Context, id model.ID[store.Variant]) (bool, error) {
	var row store.Variant
	var original store.File
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		var err error
		if row, err = orm.Require(ctx, tx, store.Variants.Query().Where(orm.Eq(store.Variants.Key(), id))); err != nil {
			return err
		}
		original, err = orm.Require(ctx, tx, store.Files.Query().Where(orm.Eq(store.Files.Key(), row.FileID)))
		return err
	})
	if err != nil {
		return true, err
	}
	if !variantAwaitingDeletion(row) {
		return row.State != string(VariantCleaned), nil
	}
	if err := m.validateVariant(row, original); err != nil {
		return true, err
	}
	eligible, err := m.cleanupEligible(row.UpdatedAt)
	if err != nil || !eligible {
		return true, err
	}
	disk, err := m.disks.Disk(storage.DiskID(row.Disk))
	if err != nil {
		return true, err
	}
	key, err := storage.ParseKey(row.ObjectKey)
	if err != nil {
		return true, err
	}
	deleteErr := disk.Delete(ctx, key, attachmentDelete(disk, row.ObjectVersion, row.ETag))
	if deleteErr != nil && (callback.ErrorIs(deleteErr, storage.PreconditionFailed) || callback.ErrorIs(deleteErr, storage.NotFound)) {
		_, statErr := disk.Stat(ctx, key, storage.ReadOptions{Version: storage.VersionID(row.ObjectVersion)})
		if callback.ErrorIs(statErr, storage.NotFound) {
			deleteErr = nil
		} else if statErr != nil {
			deleteErr = joinFailures(deleteErr, statErr)
		}
	}
	journalCtx, cancel := m.cleanupContext(ctx)
	defer cancel()
	journalErr := m.store.Write(journalCtx, func(ctx context.Context, tx *database.Tx) error {
		current, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Variants.Query()).Where(orm.Eq(store.Variants.Key(), id)))
		if err != nil {
			return err
		}
		if current.State == string(VariantCleaned) {
			deleteErr = nil
			return nil
		}
		if !variantAwaitingDeletion(current) || current.ETag != row.ETag || current.ObjectVersion != row.ObjectVersion {
			return invalid()
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		attempts := current.Attempts
		if attempts < 1<<32-1 {
			attempts++
		}
		draft := []orm.Assignment[store.Variant]{orm.Set(store.Variants.Attempts, attempts), orm.Set(store.Variants.UpdatedAt, now)}
		if deleteErr == nil {
			draft = append(draft, orm.Set(store.Variants.State, string(VariantCleaned)), orm.Set(store.Variants.LastFailure, ""))
		} else if current.State == string(VariantCleanup) {
			draft = append(draft, orm.Set(store.Variants.LastFailure, "storage_delete_failed"))
		}
		_, err = orm.Update(ctx, tx, store.Variants.Query(), store.Variants.Key(), id, draft...)
		return err
	})
	return deleteErr != nil || journalErr != nil, joinFailures(deleteErr, journalErr)
}

func variantAwaitingDeletion(row store.Variant) bool {
	return row.State == string(VariantCleanup) || row.State == string(VariantUncertain) && row.LastFailure == variantCleanupWithoutETag
}

// sweepVariants retries variant cleanup and settles variant intents whose
// writer and provider request are bounded by the settlement cutoff. Variants
// are derived and never ready while unresolved, so a present object of an
// aged intent is deleted instead of published.
func (m *Manager) sweepVariants(ctx context.Context, cutoff, cleanupCutoff temporal.DateTime, limit int) error {
	return sweepRows(ctx, m, &m.variantSweep, limit, func(after sweepPosition[store.Variant], limit int) ([]store.Variant, error) {
		v := store.Variants
		awaitingDeletion := orm.Or(orm.Eq(v.State, string(VariantCleanup)), orm.And(orm.Eq(v.State, string(VariantUncertain)), orm.Eq(v.LastFailure, variantCleanupWithoutETag)))
		q := store.Variants.Query().Where(orm.Or(orm.And(awaitingDeletion, orm.Lte(v.UpdatedAt, cleanupCutoff)), orm.And(orm.In(v.State, string(VariantWriting), string(VariantUncertain)), orm.Ne(v.LastFailure, variantCleanupWithoutETag), orm.Lte(v.UpdatedAt, cutoff)))).OrderBy(orm.Asc(v.UpdatedAt), orm.Asc(v.ID)).Limit(limit)
		if !after.id.IsZero() {
			q = q.Where(orm.Or(orm.Gt(v.UpdatedAt, after.updatedAt), orm.And(orm.Eq(v.UpdatedAt, after.updatedAt), orm.UUIDGreater(v.ID, after.id))))
		}
		var found []store.Variant
		err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
			var err error
			found, err = orm.All(ctx, tx, q)
			return err
		})
		return found, err
	}, func(row store.Variant) sweepPosition[store.Variant] {
		return sweepPosition[store.Variant]{updatedAt: row.UpdatedAt, id: row.ID}
	}, func(row store.Variant) (bool, error) {
		if m.isVariantWriting(row.ID) {
			return false, nil
		}
		if variantAwaitingDeletion(row) {
			waiting, err := m.cleanupVariant(ctx, row.ID)
			return !waiting, err
		}
		err := m.settleVariant(ctx, row.ID, cutoff)
		return err == nil, err
	})
}

func (m *Manager) settleVariant(ctx context.Context, id model.ID[store.Variant], cutoff temporal.DateTime) error {
	var row store.Variant
	var original store.File
	fenced := false
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		var err error
		if row, err = orm.RequireLocked(ctx, tx, orm.Lock(store.Variants.Query()).Where(orm.Eq(store.Variants.Key(), id))); err != nil {
			return err
		}
		if original, err = orm.Require(ctx, tx, store.Files.Query().Where(orm.Eq(store.Files.Key(), row.FileID))); err != nil {
			return err
		}
		if err := m.validateVariant(row, original); err != nil {
			return err
		}
		if variantAwaitingDeletion(row) || row.State != string(VariantWriting) && row.State != string(VariantUncertain) || row.UpdatedAt.UTC().After(cutoff.UTC()) {
			return nil
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		// Fence the original writer before inspecting storage.
		row, err = orm.Update(ctx, tx, store.Variants.Query(), store.Variants.Key(), id, orm.Set(store.Variants.State, string(VariantUncertain)), orm.Set(store.Variants.WriterID, m.writer), orm.Set(store.Variants.LastFailure, "automatic_settlement"), orm.Set(store.Variants.UpdatedAt, now))
		fenced = err == nil
		return err
	})
	if err != nil || !fenced {
		return err
	}
	disk, err := m.disks.Disk(storage.DiskID(row.Disk))
	if err != nil {
		return err
	}
	key, err := storage.ParseKey(row.ObjectKey)
	if err != nil {
		return err
	}
	info, statErr := disk.Stat(ctx, key, storage.ReadOptions{Version: storage.VersionID(row.ObjectVersion)})
	absent := callback.ErrorIs(statErr, storage.NotFound)
	if statErr != nil && !absent {
		return statErr
	}
	err = m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		current, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Variants.Query()).Where(orm.Eq(store.Variants.Key(), id)))
		if err != nil {
			return err
		}
		if current.State != string(VariantUncertain) || current.WriterID != m.writer || !current.UpdatedAt.UTC().Equal(row.UpdatedAt.UTC()) {
			return attachmentFailure(fault.Conflict, "variant settlement changed concurrently")
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		state, reason := VariantCleanup, ""
		if absent {
			state = VariantCleaned
		} else if info.ETag == "" {
			state, reason = VariantUncertain, variantCleanupWithoutETag
		}
		draft := []orm.Assignment[store.Variant]{
			orm.Set(store.Variants.UpdatedAt, now), orm.Set(store.Variants.LastFailure, reason),
			orm.Set(store.Variants.State, string(state)), orm.Set(store.Variants.ETag, string(info.ETag)),
		}
		if current.ObjectVersion == "" && info.Version != "" {
			draft = append(draft, orm.Set(store.Variants.ObjectVersion, string(info.Version)))
		}
		_, err = orm.Update(ctx, tx, store.Variants.Query(), store.Variants.Key(), id, draft...)
		return err
	})
	if err != nil || absent {
		return err
	}
	_, err = m.cleanupVariant(ctx, id)
	return err
}

// loadVariants attaches ready declared variants to loaded attachments using
// one bounded query. Variants no longer declared are not returned.
func (c Collection[M, K]) loadVariants(ctx context.Context, tx *database.Tx, files map[string][]Attachment[M, K]) error {
	variants := c.definition.policy.Variants
	if len(variants) == 0 {
		return nil
	}
	var ids []model.ID[store.File]
	for _, list := range files {
		for _, file := range list {
			ids = append(ids, model.IDFromBytes[store.File](file.id.Bytes()))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	v := store.Variants
	names := make([]string, len(variants))
	for i, variant := range variants {
		names[i] = string(variant.name)
	}
	rows, err := orm.All(ctx, tx, v.Query().Where(orm.In(v.FileID, ids...), orm.Eq(v.State, string(VariantReady)), orm.In(v.Name, names...)).OrderBy(orm.Asc(v.FileID), orm.Asc(v.Name)).Limit(len(ids)*MaxVariants*2+1))
	if err != nil {
		return err
	}
	if len(rows) > len(ids)*MaxVariants*2 {
		return attachmentFailure(fault.Conflict, "attachment batch exceeds its variant limit")
	}
	byFile := make(map[[16]byte][]storedVariant, len(ids))
	for _, row := range rows {
		key, err := storage.ParseKey(row.ObjectKey)
		if err != nil {
			return err
		}
		if VariantName(row.Name).Validate() != nil || storage.DiskID(row.Disk) != c.definition.policy.Disk.ID() || storage.MediaType(row.ContentType).Validate() != nil || storage.ETag(row.ETag).Validate() != nil || row.ETag == "" || storage.VersionID(row.ObjectVersion).Validate() != nil {
			return invalid()
		}
		if !validVariantKey(c.definition.owner.Scope(), row.ID, key.String()) {
			return invalid()
		}
		byFile[row.FileID.Bytes()] = append(byFile[row.FileID.Bytes()], storedVariant{info: VariantInfo{Name: VariantName(row.Name), MediaType: storage.MediaType(row.ContentType), Size: row.Size, Width: int(row.Width), Height: int(row.Height)}, disk: storage.DiskID(row.Disk), key: key, etag: storage.ETag(row.ETag), version: storage.VersionID(row.ObjectVersion)})
	}
	for subject, list := range files {
		for i := range list {
			list[i].variants = byFile[list[i].id.Bytes()]
		}
		files[subject] = list
	}
	return nil
}

// VariantPublicURLOf derives the public URL of a generated variant of a loaded
// attachment without database or storage I/O. It fails with
// VariantUnavailable until the variant has been generated.
func (c Collection[M, K]) VariantPublicURLOf(ctx context.Context, m *Manager, file Attachment[M, K], variant Variant) (string, error) {
	stored, err := c.variantOf(m, file, variant)
	if err != nil {
		return "", err
	}
	disk, err := m.disks.Disk(stored.disk)
	if err != nil {
		return "", err
	}
	return disk.PublicURL(ctx, stored.key)
}

// VariantTemporaryURLOf signs a read link for a generated variant, pinned to
// its stored version, without database or storage I/O.
func (c Collection[M, K]) VariantTemporaryURLOf(ctx context.Context, m *Manager, file Attachment[M, K], variant Variant, options storage.LinkOptions) (storage.TemporaryURL, error) {
	if options.Version != "" {
		return storage.TemporaryURL{}, invalid()
	}
	stored, err := c.variantOf(m, file, variant)
	if err != nil {
		return storage.TemporaryURL{}, err
	}
	return c.signLoadedTemporaryURL(ctx, m, stored.disk, stored.key, stored.version, stored.info.MediaType, options)
}
func (c Collection[M, K]) variantOf(m *Manager, file Attachment[M, K], variant Variant) (storedVariant, error) {
	if err := c.owns(m, file); err != nil {
		return storedVariant{}, err
	}
	if _, declared := c.definition.policy.variant(variant.name); !declared {
		return storedVariant{}, invalid()
	}
	for _, stored := range file.variants {
		if stored.info.Name == variant.name {
			return stored, nil
		}
	}
	return storedVariant{}, VariantUnavailable
}

// RegenerationOptions selects one bounded batch of ready attachments.
// Missing generates only variants without a ready file; otherwise every
// declared variant is regenerated and replaces the previous one.
type RegenerationOptions struct {
	// Missing false regenerates ready variants too. Set it true to fill only the gaps, for example after declaring
	// another variant.
	Missing bool
	// Cursor is zero for the first batch, then the previous page's Next. A cursor of another owner or collection is
	// refused.
	Cursor RegenerationCursor
	// Limit is the most attachments in the batch, from 1 to MaxRegenerationBatch; zero is refused.
	Limit int
}

// RegenerationCursor continues a regeneration run within one process.
type RegenerationCursor struct {
	owner      string
	collection string
	after      model.ID[store.File]
}

// IsZero reports whether no regeneration continuation is set.
func (c RegenerationCursor) IsZero() bool { return c.after.IsZero() }

// RegenerationPage reports one batch. Failed attachments keep their previous
// variants; rerun them after resolving the cause. Continue with Next until it
// is zero.
type RegenerationPage struct {
	Regenerated []OperationID
	Failed      []OperationID
	Next        RegenerationCursor
}

// VariantPublicationUnknown identifies an attachment whose variant publication
// commit was not acknowledged. Read the current attachment before retrying.
type VariantPublicationUnknown struct {
	operation OperationID
	cause     error
}

// Error returns the safe publication diagnostic.
func (*VariantPublicationUnknown) Error() string {
	return "attachment variant publication outcome is unknown"
}

// Operation identifies the original attachment to inspect.
func (e *VariantPublicationUnknown) Operation() OperationID { return e.operation }

// Unwrap preserves the database commit outcome.
func (e *VariantPublicationUnknown) Unwrap() error { return e.cause }

// MaxRegenerationBatch is the largest RegenerationOptions.Limit. A whole batch runs under one mutation slot and one
// Config.Timeout.
const MaxRegenerationBatch = 100

// RegenerateVariants processes one batch of this collection's ready
// attachments in ID order under one write admission slot.
func (c Collection[M, K]) RegenerateVariants(ctx context.Context, m *Manager, options RegenerationOptions) (RegenerationPage, error) {
	if err := c.checkRegistered(m); err != nil {
		return RegenerationPage{}, err
	}
	return m.RegenerateVariants(ctx, c.definition.owner.Name(), c.Name(), options)
}

// RegenerateVariants is the name-addressed form used by operational commands.
func (m *Manager) RegenerateVariants(ctx context.Context, owner extensions.OwnerName, collection Name, options RegenerationOptions) (RegenerationPage, error) {
	if err := m.Validate(); err != nil {
		return RegenerationPage{}, err
	}
	var registration Registration
	found := false
	for _, candidate := range m.collections {
		if candidate.owner == owner && candidate.name == collection {
			registration, found = candidate, true
		}
	}
	if !found || len(registration.policy.Variants) == 0 || options.Limit < 1 || options.Limit > MaxRegenerationBatch {
		return RegenerationPage{}, invalid()
	}
	if !options.Cursor.IsZero() && (options.Cursor.owner != string(owner) || options.Cursor.collection != string(collection)) {
		return RegenerationPage{}, invalid()
	}
	var page RegenerationPage
	err := m.calls.Run(ctx, "attachment variant regeneration", func(ctx context.Context) error {
		var ids []model.ID[store.File]
		err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
			f := store.Files
			q := store.Files.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Collection, string(collection)), orm.Eq(f.State, string(Ready)))
			if !options.Cursor.IsZero() {
				q = q.Where(orm.UUIDGreater(f.ID, options.Cursor.after))
			}
			var err error
			ids, err = rows.Read(rows.SelectValue(q.OrderBy(orm.Asc(f.ID)).Limit(options.Limit+1), f.ID)).All(ctx, tx)
			return err
		})
		if err != nil {
			return err
		}
		if len(ids) > options.Limit {
			ids = ids[:options.Limit]
			page.Next = RegenerationCursor{owner: string(owner), collection: string(collection), after: ids[len(ids)-1]}
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := m.generate(ctx, id, !options.Missing); err != nil {
				var unknown *VariantPublicationUnknown
				if callback.ErrorAs(err, &unknown) {
					page.Next = RegenerationCursor{}
					return err
				}
				page.Failed = append(page.Failed, operationID(id))
				continue
			}
			page.Regenerated = append(page.Regenerated, operationID(id))
		}
		return nil
	})
	if err != nil {
		var unknown *VariantPublicationUnknown
		if !callback.ErrorAs(err, &unknown) {
			return RegenerationPage{}, err
		}
	}
	return page, err
}

// withVariants reloads the ready variants of one just-published attachment.
func (c Collection[M, K]) withVariants(ctx context.Context, m *Manager, file Attachment[M, K]) (Attachment[M, K], error) {
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		files := map[string][]Attachment[M, K]{"": {file}}
		if err := c.loadVariants(ctx, tx, files); err != nil {
			return err
		}
		file = files[""][0]
		return nil
	})
	return file, err
}
