package attachments

import "time"

import (
	"context"
	"fmt"
	"math"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/filename"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Add appends to a multiple collection and replaces a single collection.
func (c Collection[M, K]) Add(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload) (Result[M, K], error) {
	return c.write(ctx, m, owner, upload, false)
}

// Replace atomically replaces the complete collection membership. Old objects
// are eligible for cleanup only after this ownership transaction commits.
func (c Collection[M, K]) Replace(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload) (Result[M, K], error) {
	return c.write(ctx, m, owner, upload, true)
}

// write stores the upload, then publishes it in the manager's own transaction.
func (c Collection[M, K]) write(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload, replace bool) (Result[M, K], error) {
	if err := c.check(m); err != nil {
		return Result[M, K]{}, err
	}
	var result Result[M, K]
	err := m.runUpload(ctx, c.definition.policy, "attachment upload", func(ctx context.Context) error {
		return c.writeAdmitted(ctx, m, owner, upload, replace, &result)
	})
	return result, err
}

// writeAdmitted runs inside the caller's complete upload/source lifetime.
func (c Collection[M, K]) writeAdmitted(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload, replace bool, result *Result[M, K]) error {
	locale, err := c.localeName(ctx, m)
	if err != nil {
		return err
	}
	candidate, err := prepare(ctx, m, c.definition.policy, upload)
	if err != nil {
		return err
	}
	return c.writePrepared(ctx, m, owner, locale, candidate, replace, result)
}

// writePrepared shares storage, publication and recovery for an admitted upload.
func (c Collection[M, K]) writePrepared(ctx context.Context, m *Manager, owner model.Reference[M, K], locale string, candidate prepared, replace bool, result *Result[M, K]) error {
	id, release, err := c.storePrepared(ctx, m, owner, locale, candidate, true)
	if release != nil {
		defer release()
	}
	if !id.IsZero() {
		result.Operation = operationID(id)
	}
	if err != nil {
		return err
	}
	attachment, old, err := c.publish(ctx, nil, m, id, owner, replace || c.definition.policy.Cardinality == Single)
	outcome := transactionOutcome(err)
	if err != nil && outcome != database.Committed {
		if outcome == database.Unknown {
			result.Publication = PublicationUnknown
			return err
		}
		cleanupCtx, cancel := m.cleanupContext(ctx)
		defer cancel()
		journalErr := m.scheduleCleanup(cleanupCtx, id, c.queue, "publication_failed")
		if journalErr != nil {
			result.PendingCleanup = append(result.PendingCleanup, operationID(id))
			return joinFailures(err, journalErr)
		}
		status, cleanupErr := m.reconcile(cleanupCtx, id, false)
		if status.State != Cleaned {
			result.PendingCleanup = append(result.PendingCleanup, operationID(id))
		}
		return joinFailures(err, cleanupErr)
	}
	result.Publication = Published
	result.Attachment = value.Set(attachment)
	cleanupCtx, cancel := m.cleanupContext(ctx)
	defer cancel()
	cleanupErr := err
	pending, nextErr := m.cleanupMany(cleanupCtx, old)
	result.PendingCleanup = append(result.PendingCleanup, pending...)
	cleanupErr = joinFailures(cleanupErr, nextErr)
	if len(c.definition.policy.Variants) > 0 {
		// Queued variants were enqueued by the publication transaction.
		// Otherwise generate them now; a failure never unpublishes.
		result.PendingVariants = c.variantQueue != nil
		if c.variantQueue == nil {
			if variantErr := m.generate(ctx, id, false); variantErr != nil {
				result.PendingVariants = true
				cleanupErr = joinFailures(cleanupErr, variantErr)
			} else if refreshed, err := c.withVariants(ctx, m, attachment); err == nil {
				result.Attachment = value.Set(refreshed)
			}
		}
	}
	return cleanupErr
}

// storeUpload reads and checks upload, records its intent and stores its
// object, all in the manager's own transactions, and returns the stored,
// unpublished upload with the writing mark the caller releases. A required
// owner is locked while staging; otherwise an existing owner is locked and a
// missing one, such as a model a later transaction creates, is accepted.
func (c Collection[M, K]) storeUpload(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload, ownerRequired bool) (model.ID[store.File], func(), error) {
	locale, err := c.localeName(ctx, m)
	if err != nil {
		return model.ID[store.File]{}, nil, err
	}
	candidate, err := prepare(ctx, m, c.definition.policy, upload)
	if err != nil {
		return model.ID[store.File]{}, nil, err
	}
	return c.storePrepared(ctx, m, owner, locale, candidate, ownerRequired)
}

// storePrepared takes ownership of the preparation, records and stores its bytes,
// then closes both the reader and body before returning.
func (c Collection[M, K]) storePrepared(ctx context.Context, m *Manager, owner model.Reference[M, K], locale string, candidate prepared, ownerRequired bool) (resultID model.ID[store.File], resultRelease func(), resultErr error) {
	defer func() { resultErr = joinFailures(resultErr, candidate.body.close()) }()
	hookContext := BeforeContext[M, K]{Owner: owner, Collection: c.Name(), Locale: c.locale, Upload: candidate.info}
	for _, hook := range c.definition.hooks {
		if hook.Before != nil {
			if err := callback.Isolated("attachment before-store hook", func() error { return hook.Before(ctx, hookContext) }); err != nil {
				return model.ID[store.File]{}, nil, err
			}
		}
	}
	reader, err := candidate.body.open(ctx)
	if err != nil {
		return model.ID[store.File]{}, nil, err
	}
	defer func() { resultErr = joinFailures(resultErr, reader.Close()) }()
	id, err := model.NewIDAt[store.File](time.Now())
	if err != nil {
		return model.ID[store.File]{}, nil, err
	}
	release := m.markWriting(id)
	row, err := c.stage(ctx, m, id, owner, locale, candidate, ownerRequired)
	if err != nil {
		return id, release, err
	}
	disk, err := m.disks.Disk(storage.DiskID(row.Disk))
	if err != nil {
		return id, release, err
	}
	key, err := storage.ParseKey(row.ObjectKey)
	if err != nil {
		return id, release, err
	}
	stored, putErr := disk.Put(ctx, key, reader, storage.PutOptions{ContentType: candidate.info.MediaType, Size: value.Set(candidate.info.Size), Checksum: value.Set(candidate.digest), Condition: storage.IfAbsent()})
	if putErr != nil {
		journalErr := m.recordPutFailure(ctx, id, putErr)
		if journalErr != nil {
			journalErr = joinFailures(journalErr, m.fenceOriginal(ctx, id, disk, key))
		}
		return id, release, joinFailures(putErr, journalErr)
	}
	if stored.Object.ETag == "" {
		cause := storageFailure(storage.IntegrityFailed, storage.PutOperation, storage.Applied, nil)
		journalErr := m.recordPutFailure(ctx, id, cause)
		if journalErr != nil {
			journalErr = joinFailures(journalErr, m.fenceOriginal(ctx, id, disk, key))
		}
		return id, release, joinFailures(cause, journalErr)
	}
	pinCtx, pinCancel := m.cleanupContext(ctx)
	defer pinCancel()
	err = m.pinStored(pinCtx, id, stored.Object)
	if err != nil {
		err = joinFailures(err, m.fenceOriginal(ctx, id, disk, key))
	}
	return id, release, err
}

// Accepts reports whether file satisfies the collection's policy, using the same
// filename, size and byte-detected media checks as Add and Replace, including
// image inspection under an image plan, without storage or database work. It
// returns false for a refused file and an error only when checking fails. Image
// transformation limits and the number of files are checked by the write, which
// stays authoritative. A localized collection needs no chosen locale here.
//
// Wrap it in validation.Custom with an application rule ID, so that a refused
// file answers as a validation issue of its form field instead of failing the write.
//
// Example: Documents.Accepts(ctx, manager, file)
func (c Collection[M, K]) Accepts(ctx context.Context, m *Manager, file FileSource) (bool, error) {
	if err := c.checkRegistered(m); err != nil {
		return false, err
	}
	return c.acceptsFile(ctx, m, file)
}

// acceptsFile is Accepts for a collection that the caller knows as registered.
func (c Collection[M, K]) acceptsFile(ctx context.Context, m *Manager, file FileSource) (bool, error) {
	if file == nil {
		return false, invalid()
	}
	policy := c.definition.policy
	if !validFilename(filename.StripInvisible(file.Name())) {
		return false, nil
	}
	// Admission covers capture, inspection and actual cleanup.
	accepted := false
	err := m.runUpload(ctx, policy, "attachment acceptance", func(ctx context.Context) error {
		_, err := withFile(ctx, file, func(input Upload) (struct{}, error) {
			candidate, err := prepareInput(ctx, m, policy, input, false)
			if err != nil {
				var cleanup *upload.CleanupError
				if matched, inspectionErr := callback.ErrorAsResult(err, &cleanup); matched || inspectionErr != nil {
					return struct{}{}, joinFailures(err, inspectionErr)
				}
				var readFailure *upload.ReadError
				if matched, inspectionErr := callback.ErrorAsResult(err, &readFailure); matched || inspectionErr != nil {
					return struct{}{}, joinFailures(err, inspectionErr)
				}
				if callback.ErrorIs(err, fault.Invalid) || callback.ErrorIs(err, storage.LimitExceeded) {
					return struct{}{}, nil
				}
				return struct{}{}, err
			}
			err = candidate.body.close()
			accepted = err == nil
			return struct{}{}, err
		})
		return err
	})
	return accepted, err
}

// Prepared is an upload read, checked and stored for one owner's collection
// but not yet published. Publish it with ReplaceIn or AddIn inside a
// transaction that begins after Prepare returned, within StoredGrace;
// otherwise ReconcilePending reclaims it. Discard reclaims it without waiting for
// StoredGrace; a CleanupGrace still applies.
type Prepared[M any, K comparable] struct {
	operation  OperationID
	collection Name
	locale     string
}

// Operation is the durable upload intent, for Manager.Inspect.
func (p Prepared[M, K]) Operation() OperationID { return p.operation }

// IsZero reports whether no prepared upload operation is set.
func (p Prepared[M, K]) IsZero() bool { return p.operation.IsZero() }

// Format writes a label without exposing the prepared upload reference.
func (Prepared[M, K]) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte("prepared attachment upload"))
}

// Prepare reads, checks and stores upload for owner's collection without
// publishing it, in the manager's own transactions. Call it before the
// transaction that publishes it begins, so that transaction needs only its own
// connection and sees the stored upload. An existing owner is locked while the
// upload is recorded, keeping its intent bound exact; owner may also be a model
// the publishing transaction creates, with its key chosen beforehand. On an
// error the returned value names any recorded intent.
func (c Collection[M, K]) Prepare(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload) (Prepared[M, K], error) {
	if err := c.check(m); err != nil {
		return Prepared[M, K]{}, err
	}
	var prepared Prepared[M, K]
	err := m.runUpload(ctx, c.definition.policy, "attachment upload", func(ctx context.Context) error {
		return c.prepareAdmitted(ctx, m, owner, upload, &prepared)
	})
	return prepared, err
}

func (c Collection[M, K]) prepareAdmitted(ctx context.Context, m *Manager, owner model.Reference[M, K], upload Upload, prepared *Prepared[M, K]) error {
	locale, err := c.localeName(ctx, m)
	if err != nil {
		return err
	}
	id, release, err := c.storeUpload(ctx, m, owner, upload, false)
	if release != nil {
		defer release()
	}
	if !id.IsZero() {
		*prepared = Prepared[M, K]{operation: operationID(id), collection: c.Name(), locale: locale}
	}
	return err
}

// AddIn publishes a prepared upload into owner's collection inside tx, a
// transaction of the extension store's pool, using only that transaction: the
// owner may be one tx created, and the attachment becomes visible when tx
// commits. A failure, including a rollback, leaves the prepared upload for
// Discard or ReconcilePending. Old-object cleanup and unqueued variant
// generation run after tx commits; their failure is the transaction's
// after-commit error. ReconcilePending finishes cleanup, but missing variants
// need GenerateVariants or RegenerateVariants.
// A capped Multiple collection requires READ COMMITTED to check its file cap.
func (c Collection[M, K]) AddIn(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], prepared Prepared[M, K]) (Result[M, K], error) {
	return c.publishPrepared(ctx, tx, m, owner, prepared, false)
}

// ReplaceIn publishes a prepared upload as owner's complete collection
// inside tx; see AddIn.
func (c Collection[M, K]) ReplaceIn(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], prepared Prepared[M, K]) (Result[M, K], error) {
	return c.publishPrepared(ctx, tx, m, owner, prepared, true)
}

func (c Collection[M, K]) publishPrepared(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], prepared Prepared[M, K], replace bool) (Result[M, K], error) {
	if err := c.check(m); err != nil {
		return Result[M, K]{}, err
	}
	if err := m.joinable(tx); err != nil {
		return Result[M, K]{}, err
	}
	result := Result[M, K]{Operation: prepared.operation}
	err := m.calls.Run(ctx, "attachment publication", func(ctx context.Context) error {
		if err := c.checkPrepared(ctx, m, prepared); err != nil {
			return err
		}
		if c.definition.policy.Cardinality == Multiple && c.definition.policy.MaxFiles > 0 {
			if err := extensionstore.RequireReadCommitted(ctx, tx, "publish into a capped attachment collection in a READ COMMITTED transaction"); err != nil {
				return err
			}
		}
		id := model.IDFromBytes[store.File](prepared.operation.Bytes())
		attachment, old, err := c.publish(ctx, tx, m, id, owner, replace || c.definition.policy.Cardinality == Single)
		if err != nil {
			return err
		}
		result.Publication = Published
		result.Attachment = value.Set(attachment)
		return c.afterCommit(tx, m, id, old, &result)
	})
	return result, err
}

// Discard reclaims a prepared upload that will not be published, instead of
// leaving it to ReconcilePending. A published upload is refused with fault.Conflict and
// kept. It decides by the state of the upload in the database and first waits for a
// transaction that still publishes it, for CleanupTimeout at most, so it is safe after an
// unknown commit too.
// With a CleanupGrace, ReconcilePending deletes the stored file after that time.
func (c Collection[M, K]) Discard(ctx context.Context, m *Manager, prepared Prepared[M, K]) error {
	if err := c.check(m); err != nil {
		return err
	}
	return m.calls.Run(ctx, "attachment discard", func(ctx context.Context) error {
		if err := c.checkPrepared(ctx, m, prepared); err != nil {
			return err
		}
		cleanupCtx, cancel := m.cleanupContext(ctx)
		defer cancel()
		id := model.IDFromBytes[store.File](prepared.operation.Bytes())
		if err := m.scheduleCleanup(cleanupCtx, id, c.queue, "discarded"); err != nil {
			return err
		}
		_, err := m.reconcile(cleanupCtx, id, false)
		return err
	})
}

// DiscardOnRollback ends a write that publishes prepared with AddIn or ReplaceIn. err
// is what its transaction returned. When err shows that nothing was committed, the
// upload is discarded at once, even after ctx ended; with a CleanupGrace,
// ReconcilePending deletes the stored file after that time. In every other case, such as
// an unknown commit, the upload is not discarded; call Discard or leave it to
// ReconcilePending. The result is err, joined with a failure to discard. A nil err or
// a zero prepared upload does nothing.
func (c Collection[M, K]) DiscardOnRollback(ctx context.Context, m *Manager, prepared Prepared[M, K], err error) error {
	return discardOnRollback(ctx, prepared, err, func(ctx context.Context) error { return c.Discard(ctx, m, prepared) })
}

// discardOnRollback decides for collections and slot handles alike. Discard itself
// refuses a published upload, so an application error that hides a commit loses no file.
func discardOnRollback[M any, K comparable](ctx context.Context, prepared Prepared[M, K], err error, discard func(context.Context) error) error {
	if err == nil || prepared.IsZero() {
		return err
	}
	if ctx == nil {
		return joinFailures(err, invalid())
	}
	if outcome := transactionOutcome(err); outcome != database.RolledBack && outcome != database.NoCommit {
		return err
	}
	return joinFailures(err, discard(context.WithoutCancel(ctx)))
}

func (c Collection[M, K]) checkPrepared(ctx context.Context, m *Manager, prepared Prepared[M, K]) error {
	locale, err := c.localeName(ctx, m)
	if err != nil {
		return err
	}
	if prepared.IsZero() || prepared.collection != c.Name() || prepared.locale != locale {
		return attachmentFailure(fault.Invalid, "prepared upload belongs to another collection or locale")
	}
	return nil
}

// ownerIntentBound refuses more than MaxOwnerIntents unresolved intents for one
// owner, counting adding intents about to be recorded. Hold the owner lock.
func ownerIntentBound(ctx context.Context, tx *database.Tx, scope, subject string, adding int64) error {
	f := store.Files
	count, err := orm.Count(ctx, tx, store.Files.Query().Where(orm.Eq(f.Scope, scope), orm.Eq(f.SubjectKey, subject), orm.Ne(f.State, string(Cleaned)), orm.Ne(f.State, string(Retained))))
	if err != nil {
		return err
	}
	if count+adding > MaxOwnerIntents {
		return attachmentFailure(fault.Conflict, "attachment owner has too many unresolved intents")
	}
	return nil
}

// joinable accepts a transaction of the extension store's pool, which a
// publication can join.
func (m *Manager) joinable(tx *database.Tx) error {
	if tx == nil || !tx.BelongsTo(m.store.Database()) {
		return invalid()
	}
	return nil
}

// afterCommit schedules the work that follows a publication inside outer. It
// runs only after outer commits: old objects stay owned by outer's pending
// changes until then, and this call must not wait on outer's locks.
func (c Collection[M, K]) afterCommit(outer *database.Tx, m *Manager, id model.ID[store.File], old []model.ID[store.File], result *Result[M, K]) error {
	for _, previous := range old {
		result.PendingCleanup = append(result.PendingCleanup, operationID(previous))
	}
	generate := len(c.definition.policy.Variants) > 0 && c.variantQueue == nil
	result.PendingVariants = len(c.definition.policy.Variants) > 0
	if !generate {
		id = model.ID[store.File]{}
	}
	return m.afterCommitWork(outer, old, id)
}

// afterCommitWork shares committed retirement cleanup and optional generation.
// A zero generate ID schedules cleanup only.
func (m *Manager) afterCommitWork(outer *database.Tx, old []model.ID[store.File], generate model.ID[store.File]) error {
	if len(old) == 0 && generate.IsZero() {
		return nil
	}
	return outer.AfterCommit(func(ctx context.Context) error {
		// The publication is committed: a caller that stops waiting does not
		// cancel this work, which the manager's call timeout and shutdown bound.
		return m.calls.Run(context.WithoutCancel(ctx), "attachment after-commit work", func(ctx context.Context) error {
			cleanupCtx, cancel := m.cleanupContext(ctx)
			defer cancel()
			_, err := m.cleanupMany(cleanupCtx, old)
			if !generate.IsZero() {
				err = joinFailures(err, m.generate(ctx, generate, false))
			}
			return err
		})
	})
}

func transactionOutcome(err error) database.Outcome {
	if err == nil {
		return database.Committed
	}
	outcome := database.Unknown
	if inspectionErr := callback.Isolated("attachment transaction outcome", func() error {
		found := false
		complete := errorgraph.Walk(err, func(current error) bool {
			detail, matched := errorgraph.AsShallow[*database.Error](current)
			if matched {
				found = true
				if detail != nil {
					outcome = detail.Outcome()
				}
			}
			return !matched
		})
		if complete && !found {
			outcome = database.NoCommit
		}
		return nil
	}); inspectionErr != nil {
		return database.Unknown
	}
	return outcome
}
func (m *Manager) cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), m.config.CleanupTimeout)
}

// stage records the upload intent in the manager's own transaction, so it
// stays visible for settlement whatever happens next. A publication inside a
// caller's transaction may be for an owner only that transaction can see, so
// the owner is then locked and checked when publishing instead.
func (c Collection[M, K]) stage(ctx context.Context, m *Manager, id model.ID[store.File], owner model.Reference[M, K], locale string, candidate prepared, ownerRequired bool) (store.File, error) {
	var result store.File
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		// The owner lock serializes intent counting for one owner. A prepared
		// upload may be for a model its publishing transaction creates later;
		// publication then recounts under that lock.
		subject, err := c.definition.owner.Lock(ctx, tx, m.store.Registry(), owner)
		if !ownerRequired && callback.ErrorIs(err, database.NotFound) {
			subject, err = c.definition.owner.Subject(owner)
		}
		if err != nil {
			return err
		}
		key, err := objectKey(subject.Scope, id)
		if err != nil {
			return err
		}
		if err := ownerIntentBound(ctx, tx, subject.Scope, subject.Key, 1); err != nil {
			return err
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		result, err = orm.Insert(ctx, tx, store.Files.Table, orm.Set(store.Files.ID, id), orm.Set(store.Files.Owner, string(c.definition.owner.Name())), orm.Set(store.Files.Scope, subject.Scope), orm.Set(store.Files.SubjectKey, subject.Key), orm.Set(store.Files.Identity, subject.Identity), orm.Set(store.Files.Collection, string(c.Name())), orm.Set(store.Files.Locale, locale), orm.Set(store.Files.Single, c.definition.policy.Cardinality == Single), orm.Set(store.Files.Disk, string(c.definition.policy.Disk.ID())), orm.Set(store.Files.ObjectKey, key.String()), orm.Set(store.Files.OriginalName, candidate.info.OriginalName), orm.Set(store.Files.ContentType, string(candidate.info.MediaType)), orm.Set(store.Files.Size, candidate.info.Size), orm.Set(store.Files.Digest, candidate.digest.String()), orm.Set(store.Files.ETag, ""), orm.Set(store.Files.ObjectVersion, ""), orm.Set(store.Files.Width, int32(candidate.info.Width)), orm.Set(store.Files.Height, int32(candidate.info.Height)), orm.Set(store.Files.Properties, candidate.properties), orm.Set(store.Files.SortOrder, 0), orm.Set(store.Files.State, string(Writing)), orm.Set(store.Files.WriterID, m.writer), orm.Set(store.Files.Attempts, 0), orm.Set(store.Files.LastFailure, ""), orm.Set(store.Files.CreatedAt, now), orm.Set(store.Files.UpdatedAt, now))
		return err
	})
	if err != nil {
		return store.File{}, err
	}
	return result, nil
}
func (m *Manager) pinStored(ctx context.Context, id model.ID[store.File], object storage.ObjectInfo) error {
	return m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), id)))
		if err != nil {
			return err
		}
		if _, err := m.validateRow(row); err != nil {
			return err
		}
		if row.State != string(Writing) || row.WriterID != m.writer || row.ObjectKey != object.Key.String() || row.Size != object.Size {
			return invalid()
		}
		checksum, ok := object.Checksum.Get()
		if !ok || checksum.String() != row.Digest {
			return invalid()
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		_, err = orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, orm.Set(store.Files.ETag, string(object.ETag)), orm.Set(store.Files.ObjectVersion, string(object.Version)), orm.Set(store.Files.State, string(Stored)), orm.Set(store.Files.UpdatedAt, now))
		return err
	})
}
func (m *Manager) recordPutFailure(ctx context.Context, id model.ID[store.File], cause error) error {
	// Only an explicit Unchanged storage result proves this invocation published
	// nothing. Unknown, Applied and extension failures remain visible for settlement.
	next := Uncertain
	if storageUnchanged(cause) {
		next = Cleaned
	}
	cleanupCtx, cancel := m.cleanupContext(ctx)
	defer cancel()
	return m.store.Write(cleanupCtx, func(ctx context.Context, tx *database.Tx) error {
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), id)))
		if err != nil {
			return err
		}
		if row.WriterID != m.writer || row.State != string(Writing) {
			return invalid()
		}
		if _, err := m.validateRow(row); err != nil {
			return err
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		_, err = orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, orm.Set(store.Files.State, string(next)), orm.Set(store.Files.LastFailure, "upload_failed"), orm.Set(store.Files.UpdatedAt, now))
		return err
	})
}

func (c Collection[M, K]) publish(ctx context.Context, outer *database.Tx, m *Manager, id model.ID[store.File], owner model.Reference[M, K], replace bool) (Attachment[M, K], []model.ID[store.File], error) {
	var result Attachment[M, K]
	var removed []model.ID[store.File]
	body := func(ctx context.Context, tx *database.Tx) error {
		subject, err := c.definition.owner.Lock(ctx, tx, m.store.Registry(), owner)
		if err != nil {
			return err
		}
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), id)))
		if outer != nil && callback.ErrorIs(err, database.NotFound) {
			return attachmentFailure(fault.Invalid, "prepared upload is not visible to this transaction; prepare it before the transaction begins")
		}
		if err != nil {
			return err
		}
		if _, err := m.validateRow(row); err != nil {
			return err
		}
		if row.State != string(Stored) || row.WriterID != m.writer || row.Scope != subject.Scope || row.SubjectKey != subject.Key || row.Collection != string(c.Name()) {
			return attachmentFailure(fault.Conflict, "upload is no longer available for publication")
		}
		f := store.Files
		if outer != nil {
			// Staging locked only an owner that already existed; recount
			// under this lock, including the upload being published.
			if err := ownerIntentBound(ctx, tx, subject.Scope, subject.Key, 0); err != nil {
				return err
			}
		}
		existing, err := orm.All(ctx, tx, store.Files.Query().Where(orm.Eq(f.Scope, subject.Scope), orm.Eq(f.SubjectKey, subject.Key), orm.Eq(f.Collection, row.Collection), orm.Eq(f.Locale, row.Locale), orm.Eq(f.State, string(Ready))).OrderBy(orm.Asc(f.SortOrder), orm.Asc(f.ID)).Limit(MaxCollectionFiles+1))
		if err != nil {
			return err
		}
		if len(existing) > MaxCollectionFiles || !replace && len(existing) >= c.definition.policy.MaxFiles {
			return attachmentFailure(fault.Conflict, "attachment collection is full")
		}
		position := int32(0)
		if len(existing) > 0 {
			if replace {
				position = existing[0].SortOrder
			} else {
				if existing[len(existing)-1].SortOrder == math.MaxInt32 {
					return attachmentFailure(fault.Conflict, "attachment collection needs reordering")
				}
				position = existing[len(existing)-1].SortOrder + 1
			}
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		if replace {
			for _, previous := range existing {
				if _, err := m.validateRow(previous); err != nil {
					return err
				}
				removed = append(removed, previous.ID)
			}
			if err := m.retireFiles(ctx, tx, c.queue, removed); err != nil {
				return err
			}
		}
		row, err = orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, orm.Set(store.Files.State, string(Ready)), orm.Set(store.Files.SortOrder, position), orm.Set(store.Files.UpdatedAt, now))
		if err != nil {
			return err
		}
		result, err = c.attachment(m, row)
		if err != nil {
			return err
		}
		for _, hook := range c.definition.hooks {
			if hook.AfterStored != nil {
				if err := callback.Isolated("attachment after-store hook", func() error { return hook.AfterStored(ctx, tx, result) }); err != nil {
					return err
				}
			}
		}
		// A hook may have modified the owner through this transaction. Publication
		// still requires an active owner after all hooks complete.
		if _, err = c.definition.owner.Lock(ctx, tx, m.store.Registry(), owner); err != nil {
			return err
		}
		final, err := orm.Require(ctx, tx, store.Files.Query().Where(orm.Eq(store.Files.Key(), id)))
		if err != nil {
			return err
		}
		// Hooks can issue SQL in this transaction. Revalidate ownership and the
		// exact acknowledged bytes before claiming a ready attachment.
		if final.Scope != row.Scope || final.SubjectKey != row.SubjectKey || final.Disk != row.Disk || final.ObjectKey != row.ObjectKey || final.ETag != row.ETag || final.ObjectVersion != row.ObjectVersion || final.Digest != row.Digest || final.Size != row.Size || final.WriterID != row.WriterID || final.Single != row.Single || final.ContentType != row.ContentType || final.OriginalName != row.OriginalName || final.Width != row.Width || final.Height != row.Height {
			return invalid()
		}
		if len(c.definition.policy.Variants) > 0 {
			if err := c.variantQueue.enqueue(ctx, tx, operationID(id)); err != nil {
				return err
			}
		}
		result, err = c.attachment(m, final)
		return err
	}
	// Savepoint cleanup may join the body error with other failures. Retain
	// only this owner's immutable diagnostic before crossing that boundary;
	// the entire returned graph still owns cleanup and unknown outcomes.
	var diagnostic string
	publish := func(ctx context.Context, tx *database.Tx) error {
		err := body(ctx, tx)
		diagnostic, _ = safeerror.OwnedMessage(err)
		return err
	}
	var err error
	if outer != nil {
		err = m.store.Join(ctx, outer, publish)
	} else {
		err = m.store.Write(ctx, publish)
	}
	if diagnostic != "" {
		err = safeerror.Owned(diagnostic, err)
	}
	return result, removed, err
}

func (m *Manager) scheduleCleanup(ctx context.Context, id model.ID[store.File], queue *Queue, failure string) error {
	return m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), id)))
		if err != nil {
			return err
		}
		if _, err := m.validateRow(row); err != nil {
			return err
		}
		if row.State == string(CleanupPending) || row.State == string(Cleaned) {
			return nil
		}
		if row.State != string(Stored) {
			return attachmentFailure(fault.Conflict, "upload cannot be scheduled for cleanup")
		}
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		if _, err := orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, orm.Set(store.Files.State, string(CleanupPending)), orm.Set(store.Files.LastFailure, failure), orm.Set(store.Files.UpdatedAt, now)); err != nil {
			return err
		}
		return queue.enqueue(ctx, tx, operationID(id))
	})
}
