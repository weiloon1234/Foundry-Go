package attachments

import (
	"context"
	"io"
	"math"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	rowset "github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/internal/storageio"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// ReconcileResult reports durable operation state, cleanup attempt count and a safe
// failure classification. On a transaction error, reconciliation reports the
// committed row after a confirmed commit, the last observation after rollback,
// or only Operation when the commit outcome is unknown or no row was read yet.
type ReconcileResult struct {
	Operation OperationID
	State     State
	Attempts  uint32
	Failure   string
}

func status(row store.File) ReconcileResult {
	return ReconcileResult{Operation: operationID(row.ID), State: State(row.State), Attempts: row.Attempts, Failure: row.LastFailure}
}

// reconcileWrite keeps the last locked observation until the outer transaction
// confirms the candidate. The incoming row covers failures before lock acquisition.
func (m *Manager) reconcileWrite(ctx context.Context, previous store.File, change func(context.Context, *database.Tx, store.File) (store.File, error)) (store.File, error) {
	var candidate store.File
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		row, err := orm.RequireLocked(ctx, tx, orm.Lock(store.Files.Query()).Where(orm.Eq(store.Files.Key(), previous.ID)))
		if err != nil {
			return err
		}
		previous = row
		updated, err := change(ctx, tx, row)
		if err == nil {
			candidate = updated
		}
		return err
	})
	if candidate.ID.IsZero() {
		return previous, err
	}
	if sqloutcome.ConfirmedOuterCommit(err) {
		return candidate, err
	}
	switch transactionOutcome(err) {
	case database.RolledBack, database.NoCommit:
		return previous, err
	default:
		return store.File{ID: previous.ID}, err
	}
}

// Reconcile cleans retired or abandoned stored uploads, preserving ready and retained
// files and refusing unsettled writers.
func (m *Manager) Reconcile(ctx context.Context, id OperationID) (ReconcileResult, error) {
	if err := m.Validate(); err != nil {
		return ReconcileResult{}, err
	}
	if id.IsZero() {
		return ReconcileResult{}, invalid()
	}
	var result ReconcileResult
	err := m.calls.Run(ctx, "attachment reconciliation", func(ctx context.Context) error {
		var err error
		result, err = m.reconcile(ctx, fileID(id), true)
		return err
	})
	return result, err
}

// reconcile only deletes a known published object of a completed storage write.
// Moving Stored to Cleanup fences finalization in every process before I/O.
func (m *Manager) reconcile(ctx context.Context, id model.ID[store.File], allowStored bool) (ReconcileResult, error) {
	return m.reconcileFile(ctx, store.File{ID: id}, allowStored)
}

func (m *Manager) reconcileFile(ctx context.Context, previous store.File, allowStored bool) (ReconcileResult, error) {
	id := previous.ID
	row, err := m.reconcileWrite(ctx, previous, func(ctx context.Context, tx *database.Tx, row store.File) (store.File, error) {
		if _, err := m.validateRow(row); err != nil {
			return row, err
		}
		switch State(row.State) {
		case Ready, Cleaned, Retained:
			return row, nil
		case Writing, Uncertain:
			return row, attachmentFailure(fault.Conflict, "upload needs explicit writer and storage settlement")
		case Stored:
			now, err := m.store.Now()
			if err != nil {
				return row, err
			}
			if !allowStored || m.isWriting(id) || now.UTC().Sub(row.UpdatedAt.UTC()) < m.config.StoredGrace {
				return row, attachmentFailure(fault.Conflict, "stored upload is still reserved for publication")
			}
			return orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, orm.Set(store.Files.State, string(CleanupPending)), orm.Set(store.Files.LastFailure, "publication_abandoned"), orm.Set(store.Files.UpdatedAt, now))
		case CleanupPending:
			return row, nil
		default:
			return row, invalid()
		}
	})
	if err != nil {
		return status(row), err
	}
	if row.State == string(Ready) || row.State == string(Cleaned) || row.State == string(Retained) {
		return status(row), nil
	}
	disk, err := m.disks.Disk(storage.DiskID(row.Disk))
	if err != nil {
		return status(row), err
	}
	key, err := storage.ParseKey(row.ObjectKey)
	if err != nil {
		return status(row), err
	}
	// Derived variants are removed first; the original stays pending (and is
	// retried) until every variant is confirmed deleted.
	pending, deleteErr := m.cleanupVariantsOf(ctx, id)
	if deleteErr == nil {
		eligible, err := m.cleanupEligible(row.UpdatedAt)
		if err != nil || !eligible || pending {
			return status(row), err
		}
		deleteErr = disk.Delete(ctx, key, attachmentDelete(disk, row.ObjectVersion, row.ETag))
		if deleteErr != nil && (callback.ErrorIs(deleteErr, storage.PreconditionFailed) || callback.ErrorIs(deleteErr, storage.NotFound)) {
			// Conditional deletion of an already absent version may conflict. Only
			// confirmed absence is success; a changed current object is never deleted.
			_, statErr := disk.Stat(ctx, key, storage.ReadOptions{Version: storage.VersionID(row.ObjectVersion)})
			if callback.ErrorIs(statErr, storage.NotFound) {
				deleteErr = nil
			} else if statErr != nil {
				deleteErr = joinFailures(deleteErr, statErr)
			}
		}
	}
	journalCtx, cancel := m.cleanupContext(ctx)
	defer cancel()
	final, journalErr := m.reconcileWrite(journalCtx, row, func(ctx context.Context, tx *database.Tx, current store.File) (store.File, error) {
		if _, err := m.validateRow(current); err != nil {
			return current, err
		}
		if current.State == string(Cleaned) {
			deleteErr = nil
			return current, nil
		}
		if current.State != string(CleanupPending) || current.ETag != row.ETag || current.ObjectVersion != row.ObjectVersion {
			return current, invalid()
		}
		now, err := m.store.Now()
		if err != nil {
			return current, err
		}
		attempts := current.Attempts
		if attempts < math.MaxUint32 {
			attempts++
		}
		draft := []orm.Assignment[store.File]{orm.Set(store.Files.Attempts, attempts), orm.Set(store.Files.UpdatedAt, now)}
		if deleteErr == nil {
			draft = append(draft, orm.Set(store.Files.State, string(Cleaned)), orm.Set(store.Files.LastFailure, ""))
		} else {
			draft = append(draft, orm.Set(store.Files.LastFailure, "storage_delete_failed"))
		}
		return orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), id, draft...)
	})
	if journalErr != nil {
		return status(final), joinFailures(deleteErr, journalErr)
	}
	return status(final), deleteErr
}

// attachmentDelete is only for validated attachment keys whose cleanup/tombstone
// state has committed. Originals use a fresh file ID; each variant generation
// uses a fresh variant ID. Both are created once with IfAbsent, never replaced,
// and terminal rows never become live again. Therefore an unconditional delete
// cannot remove a later live generation. The namespace must remain exclusively
// attachment-owned. General storage operations must still require capabilities.
func attachmentDelete(disk *storage.Disk, version, etag string) storage.DeleteOptions {
	if version != "" || disk.Capabilities().ConditionalDelete {
		return pinnedDelete(version, etag)
	}
	return storage.DeleteOptions{}
}

// pinnedDelete selects the immutable version alone when present (AWS cannot
// combine a version selector with IfMatch). Otherwise the ETag preserves a
// concurrent replacement. Originals and variants share this strategy.
func pinnedDelete(version, etag string) storage.DeleteOptions {
	if version != "" {
		return storage.DeleteOptions{Version: storage.VersionID(version)}
	}
	return storage.DeleteOptions{IfMatch: storage.ETag(etag)}
}

// settleCutoff is the latest update time an unresolved write may have before
// automatic settlement inspects it: the longest registered disk operation
// Timeout (after which the writer's request context ended) plus SettleAfter
// (the provider's bound on completing a request it already received).
func (m *Manager) settleCutoff(now temporal.DateTime) (temporal.DateTime, error) {
	var longest time.Duration
	for _, collection := range m.collections {
		disk, err := collection.policy.Disk.Resolve(m.disks)
		if err != nil {
			return temporal.DateTime{}, err
		}
		longest = max(longest, disk.Config().Timeout)
	}
	return temporal.NewDateTime(now.UTC().Add(-(longest + m.config.SettleAfter)))
}

// sweepPosition names the last row that a sweep examined. A row that cannot be
// settled, for example because its disk is no longer registered, keeps its update
// time, as a cleanup grace counts from it. The next sweep of this manager
// continues behind the position, so such rows never hide the rows after them.
type sweepPosition[T any] struct {
	updatedAt temporal.DateTime
	id        model.ID[T]
}

// sweepReads is how many rows a sweep examines for each row that it may settle.
const sweepReads = 4

// sweepRows settles rows in the order of their update time until limit of them are
// settled or every row that was read is examined. It reads behind the stored
// position and starts again at the oldest row after the last one. settle reports
// whether the row needs no further attempt now.
func sweepRows[T, R any](ctx context.Context, m *Manager, position *sweepPosition[T], limit int, read func(after sweepPosition[T], limit int) ([]R, error), at func(R) sweepPosition[T], settle func(R) (bool, error)) error {
	m.mu.Lock()
	after := *position
	// settle skips the rows of active writers.
	reads := limit*sweepReads + len(m.writing) + len(m.variantWriting)
	m.mu.Unlock()
	found, err := read(after, reads)
	if err == nil && len(found) == 0 && !after.id.IsZero() {
		after = sweepPosition[T]{}
		found, err = read(after, reads)
	}
	if err != nil {
		return err
	}
	var failures error
	examined := 0
	for settled := 0; examined < len(found) && settled < limit; examined++ {
		if err := ctx.Err(); err != nil {
			failures = joinFailures(failures, err)
			break
		}
		done, err := settle(found[examined])
		if done {
			settled++
		}
		failures = joinFailures(failures, err)
	}
	if examined == len(found) && len(found) < reads {
		after = sweepPosition[T]{}
	} else if examined > 0 {
		after = at(found[examined-1])
	}
	m.mu.Lock()
	*position = after
	m.mu.Unlock()
	return failures
}

// ReconcilePending is an explicit bounded sweep, suitable for an ordinary
// scheduled job. It retries Cleanup whose CleanupGrace has passed and abandons
// Stored intents older than StoredGrace. Writing/Uncertain intents older than the
// settlement cutoff are inspected with Stat and settled only when storage is
// unambiguous: absent, or present with this intent's exact size and full checksum.
// Anything else stays Uncertain for operator Settle. Locally active writers are
// excluded.
//
// It settles at most limit intents, from 1 to MaxReconcileBatch, oldest first. An intent that
// fails, or still waits for one of its variants, takes no place of another one: the
// sweep goes on behind it and examines about four times limit at most. The next call of the
// same manager continues where this one stopped and starts again at the oldest intent
// after the last one. The result names every examined intent, so it can hold more than
// limit entries, and the error joins every failure. Fewer than limit results mean that no
// further intent was waiting behind them; the next call starts again at the oldest one.
//
// The same sweep retries variant cleanup, settles aged variant intents and
// scans one scoped object page for tombstoned keys after the age and cleanup grace limits.
func (m *Manager) ReconcilePending(ctx context.Context, limit int) ([]ReconcileResult, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > MaxReconcileBatch {
		return nil, invalid()
	}
	var result []ReconcileResult
	err := m.calls.Run(ctx, "attachment reconciliation sweep", func(ctx context.Context) error {
		now, err := m.store.Now()
		if err != nil {
			return err
		}
		cutoff, err := temporal.NewDateTime(now.UTC().Add(-m.config.StoredGrace))
		if err != nil {
			return err
		}
		settleCutoff, err := m.settleCutoff(now)
		if err != nil {
			return err
		}
		cleanupCutoff, err := m.cleanupCutoff()
		if err != nil {
			return err
		}
		failures := sweepRows(ctx, m, &m.fileSweep, limit, func(after sweepPosition[store.File], limit int) ([]store.FileIndex, error) {
			f := store.Files
			q := store.Files.Query().Where(orm.Or(orm.And(orm.Eq(f.State, string(CleanupPending)), orm.Lte(f.UpdatedAt, cleanupCutoff)), orm.And(orm.Eq(f.State, string(Stored)), orm.Lte(f.UpdatedAt, cutoff)), orm.And(orm.In(f.State, string(Writing), string(Uncertain)), orm.Lte(f.UpdatedAt, settleCutoff)))).OrderBy(orm.Asc(f.UpdatedAt), orm.Asc(f.ID)).Limit(limit)
			if !after.id.IsZero() {
				q = q.Where(orm.Or(orm.Gt(f.UpdatedAt, after.updatedAt), orm.And(orm.Eq(f.UpdatedAt, after.updatedAt), orm.UUIDGreater(f.ID, after.id))))
			}
			var found []store.FileIndex
			err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
				var err error
				found, err = rowset.Read(store.Index(q)).All(ctx, tx)
				return err
			})
			return found, err
		}, func(row store.FileIndex) sweepPosition[store.File] {
			return sweepPosition[store.File]{updatedAt: row.UpdatedAt, id: row.ID}
		}, func(row store.FileIndex) (bool, error) {
			if m.isWriting(row.ID) {
				return false, nil
			}
			var state ReconcileResult
			var err error
			if row.State == string(Writing) || row.State == string(Uncertain) {
				state, err = m.settle(ctx, row.ID, automaticSettlement(settleCutoff), nil)
			} else {
				state, err = m.reconcile(ctx, row.ID, true)
			}
			result = append(result, state)
			// Without an error, an original stays in cleanup only while a variant does.
			waiting := row.State == string(CleanupPending) && state.State == CleanupPending
			return err == nil && !waiting, err
		})
		// Variant journal rows share the same bounded sweep and cutoff.
		failures = joinFailures(failures, m.sweepVariants(ctx, settleCutoff, cleanupCutoff, limit))
		if cutoff.UTC().Before(settleCutoff.UTC()) {
			settleCutoff = cutoff
		}
		return joinFailures(failures, m.sweepObjects(ctx, settleCutoff, limit))
	})
	return result, err
}

// Settle abandons an unresolved upload after an explicit operator assertion.
// It never publishes attachment ownership. A matching object is read through a
// pinned validator and checksum-verified before being scheduled for cleanup.
func (m *Manager) Settle(ctx context.Context, id OperationID, settlement Settlement, queue *Queue) (ReconcileResult, error) {
	if err := m.Validate(); err != nil {
		return ReconcileResult{}, err
	}
	if id.IsZero() || settlement != WriterStoppedAndStorageSettled {
		return ReconcileResult{}, invalid()
	}
	if queue != nil {
		if err := queue.Validate(); err != nil {
			return ReconcileResult{}, err
		}
	}
	var result ReconcileResult
	err := m.calls.Run(ctx, "attachment upload settlement", func(ctx context.Context) error {
		var err error
		result, err = m.settle(ctx, fileID(id), operatorSettlement(), queue)
		return err
	})
	return result, err
}

// settlementPolicy distinguishes an operator assertion from the bounded
// automatic path, which requires an aged intent and unambiguous storage.
type settlementPolicy struct {
	automatic bool
	cutoff    temporal.DateTime
}

func operatorSettlement() settlementPolicy { return settlementPolicy{} }
func automaticSettlement(cutoff temporal.DateTime) settlementPolicy {
	return settlementPolicy{automatic: true, cutoff: cutoff}
}

func (m *Manager) settle(ctx context.Context, target model.ID[store.File], policy settlementPolicy, queue *Queue) (ReconcileResult, error) {
	if m.isWriting(target) {
		return ReconcileResult{}, attachmentFailure(fault.Conflict, "upload writer is still running")
	}
	marker := "operator_settlement"
	if policy.automatic {
		marker = "automatic_settlement"
	}
	fenced := false
	row, err := m.reconcileWrite(ctx, store.File{ID: target}, func(ctx context.Context, tx *database.Tx, row store.File) (store.File, error) {
		if _, err := m.validateRow(row); err != nil {
			return row, err
		}
		unresolved := row.State == string(Writing) || row.State == string(Uncertain)
		if policy.automatic && (!unresolved || row.UpdatedAt.UTC().After(policy.cutoff.UTC())) {
			// Another sweep has settled this upload since it was read, or settles it now.
			return row, nil
		}
		if !unresolved {
			return row, attachmentFailure(fault.Conflict, "upload does not require settlement")
		}
		now, err := m.store.Now()
		if err != nil {
			return row, err
		}
		// Fence the original writer: it can no longer pin or record this intent.
		fenced = true
		return orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), target, orm.Set(store.Files.State, string(Uncertain)), orm.Set(store.Files.WriterID, m.writer), orm.Set(store.Files.LastFailure, marker), orm.Set(store.Files.UpdatedAt, now))
	})
	if err != nil || !fenced {
		return status(row), err
	}
	result := status(row)
	disk, err := m.disks.Disk(storage.DiskID(row.Disk))
	if err != nil {
		return result, err
	}
	key, err := storage.ParseKey(row.ObjectKey)
	if err != nil {
		return result, err
	}
	info, statErr := disk.Stat(ctx, key, storage.ReadOptions{})
	absent := callback.ErrorIs(statErr, storage.NotFound)
	if statErr != nil && !absent {
		return result, statErr
	}
	if !absent {
		verified, err := m.matchesIntent(ctx, disk, key, row, info, policy.automatic)
		if err != nil {
			return result, err
		}
		if !verified {
			// Ambiguous storage stays Uncertain for an operator; never guess.
			return m.markAmbiguous(ctx, row)
		}
	}
	final, err := m.reconcileWrite(ctx, row, func(ctx context.Context, tx *database.Tx, current store.File) (store.File, error) {
		if current.State != string(Uncertain) || current.WriterID != m.writer {
			return current, attachmentFailure(fault.Conflict, "upload settlement changed concurrently")
		}
		now, err := m.store.Now()
		if err != nil {
			return current, err
		}
		draft := []orm.Assignment[store.File]{orm.Set(store.Files.UpdatedAt, now), orm.Set(store.Files.LastFailure, "")}
		if absent {
			draft = append(draft, orm.Set(store.Files.State, string(Cleaned)))
		} else {
			draft = append(draft, orm.Set(store.Files.State, string(CleanupPending)), orm.Set(store.Files.ETag, string(info.ETag)), orm.Set(store.Files.ObjectVersion, string(info.Version)))
		}
		current, err = orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), target, draft...)
		if err != nil {
			return current, err
		}
		if !absent {
			if err := queue.enqueue(ctx, tx, operationID(target)); err != nil {
				return current, err
			}
		}
		return current, nil
	})
	if err != nil || absent {
		return status(final), err
	}
	return m.reconcileFile(ctx, final, false)
}

// matchesIntent proves a present object is exactly this intent's upload. The
// automatic path accepts the provider's full SHA-256 metadata when present and
// otherwise reads the pinned bytes, like an operator settlement. A different
// size or digest is ambiguous (false), never deleted.
func (m *Manager) matchesIntent(ctx context.Context, disk *storage.Disk, key storage.ObjectKey, row store.File, info storage.ObjectInfo, automatic bool) (matched bool, err error) {
	if info.ETag == "" || info.Size != row.Size {
		if automatic {
			return false, nil
		}
		return false, storageFailure(storage.IntegrityFailed, storage.StatOperation, storage.NotApplicable, nil)
	}
	if checksum, ok := info.Checksum.Get(); ok && automatic {
		return checksum.String() == row.Digest, nil
	}
	body, opened, err := disk.Open(ctx, key, storage.ReadOptions{IfMatch: info.ETag, Version: info.Version})
	if err != nil {
		return false, err
	}
	defer func() {
		if closeErr := body.Close(); closeErr != nil {
			matched = false
			err = storageFailure(storage.Unavailable, storage.OpenOperation, storage.NotApplicable, joinFailures(err, closeErr))
		}
	}()
	if opened.Offset != 0 || opened.Length != row.Size || !matchesStoredObject(opened.Object, row.Size, info.ETag, info.Version) {
		return false, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, nil)
	}
	size, sum, err := storageio.Copy(ctx, io.Discard, body, row.Size)
	if err != nil {
		return false, err
	}
	if sum.String() != row.Digest || size != row.Size {
		if automatic {
			return false, nil
		}
		return false, storageFailure(storage.IntegrityFailed, storage.StatOperation, storage.NotApplicable, nil)
	}
	return true, nil
}
func (m *Manager) markAmbiguous(ctx context.Context, row store.File) (ReconcileResult, error) {
	final, err := m.reconcileWrite(ctx, row, func(ctx context.Context, tx *database.Tx, current store.File) (store.File, error) {
		if current.State != string(Uncertain) || current.WriterID != m.writer {
			return current, attachmentFailure(fault.Conflict, "upload settlement changed concurrently")
		}
		now, err := m.store.Now()
		if err != nil {
			return current, err
		}
		return orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), row.ID, orm.Set(store.Files.LastFailure, "settlement_ambiguous"), orm.Set(store.Files.UpdatedAt, now))
	})
	return status(final), err
}
