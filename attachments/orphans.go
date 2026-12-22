package attachments

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/extensionmaintenance"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Cursor is an opaque owner-orphan inspection continuation.
type Cursor = extensionmaintenance.Cursor

// Orphan identifies an ownerless attachment journal entry without exposing its storage
// pins.
type Orphan struct {
	Operation  OperationID   `json:"operation"`
	Collection Name          `json:"collection"`
	Locale     i18n.LocaleID `json:"locale"`
	State      State         `json:"state"`
}

// OrphanPage reports ownerless journal entries, scan count and an optional continuation.
type OrphanPage struct {
	Orphans []Orphan
	Scanned int
	Next    Cursor
}

// InspectOrphans reads one bounded page of attachment journal entries whose owners no
// longer exist.
func (m *Manager) InspectOrphans(ctx context.Context, owner extensions.OwnerName, cursor Cursor, limit int) (OrphanPage, error) {
	if err := m.Validate(); err != nil {
		return OrphanPage{}, err
	}
	var result OrphanPage
	err := m.reads.Run(ctx, "attachment orphan inspection", func(ctx context.Context) error {
		page, err := extensionmaintenance.Inspect(ctx, m.store, owner, cursor, limit, m.orphanTable(nil, nil))
		if err != nil {
			return err
		}
		result = OrphanPage{Scanned: page.Scanned, Next: page.Next}
		for _, row := range page.Rows {
			result.Orphans = append(result.Orphans, Orphan{Operation: operationID(row.ID), Collection: Name(row.Collection), Locale: i18n.LocaleID(row.Locale), State: State(row.State)})
		}
		return nil
	})
	if err != nil {
		return OrphanPage{}, err
	}
	return result, nil
}

// PruneOrphans retires the selected ready or stored orphan rows, and schedules
// cleanup again for selected rows already in cleanup. It preserves soft-deleted
// owners, and refuses unsettled writers instead of treating owner absence as
// permission to delete a possibly in-flight upload. Beside an error, Affected is
// nonzero only after a confirmed commit, and Publication is PublicationUnknown
// when the commit may have happened but is not confirmed.
func (m *Manager) PruneOrphans(ctx context.Context, owner extensions.OwnerName, ids []OperationID, queue *Queue) (ChangeResult, error) {
	if err := m.Validate(); err != nil {
		return ChangeResult{}, err
	}
	if queue != nil {
		if err := queue.Validate(); err != nil {
			return ChangeResult{}, err
		}
	}
	keys := make([]string, len(ids))
	for i, id := range ids {
		if id.IsZero() {
			return ChangeResult{}, invalid()
		}
		keys[i] = id.String()
	}
	var result ChangeResult
	err := m.calls.Run(ctx, "attachment orphan pruning", func(ctx context.Context) error {
		var scheduled []model.ID[store.File]
		count, err := extensionmaintenance.Prune(ctx, m.store, owner, keys, m.orphanTable(queue, &scheduled))
		confirmed := sqloutcome.ConfirmedOuterCommit(err)
		// A confirmed commit with no pruned row is not evidence that this prune
		// ran: the error may carry another transaction's outcome.
		if err != nil && (!confirmed || count == 0) {
			if outcome := transactionOutcome(err); !confirmed && (outcome == database.Unknown || outcome == database.Committed) {
				result.Publication = PublicationUnknown
			}
			return err
		}
		result.Publication = Published
		result.Affected = count
		cleanupCtx, cancel := m.cleanupContext(ctx)
		defer cancel()
		pending, cleanupErr := m.cleanupMany(cleanupCtx, scheduled)
		result.PendingCleanup = pending
		return joinFailures(err, cleanupErr)
	})
	return result, err
}
func (m *Manager) orphanTable(queue *Queue, scheduled *[]model.ID[store.File]) extensionmaintenance.Table[store.FileIndex] {
	return extensionmaintenance.Table[store.FileIndex]{
		Name: "attachments",
		ValidKey: func(key string) bool {
			id, err := model.ParseID[store.File](key)
			return err == nil && !id.IsZero() && id.String() == key
		},
		Scan: func(ctx context.Context, tx *database.Tx, owner extensions.OwnerName, scope, after string, limit int) ([]store.FileIndex, error) {
			f := store.Files
			q := store.Files.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope), orm.Ne(f.State, string(Cleaned)), orm.Ne(f.State, string(Retained))).OrderBy(orm.Asc(f.ID)).Limit(limit)
			if after != "" {
				id, err := model.ParseID[store.File](after)
				if err != nil {
					return nil, err
				}
				// PostgreSQL orders UUID keys bytewise. Reuse the generated field's
				// exact owner/codec metadata at this explicit range boundary.
				q = q.Where(orm.UUIDGreater(f.ID, id))
			}
			return rows.Read(store.Index(q)).All(ctx, tx)
		},
		Lock: func(ctx context.Context, tx *database.Tx, owner extensions.OwnerName, scope string, keys []string) ([]store.FileIndex, error) {
			ids := make([]model.ID[store.File], len(keys))
			for i, key := range keys {
				id, err := model.ParseID[store.File](key)
				if err != nil {
					return nil, err
				}
				ids[i] = id
			}
			f := store.Files
			return rows.ForUpdate(rows.Read(store.Index(store.Files.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope), orm.In(f.ID, ids...), orm.Ne(f.State, string(Cleaned)), orm.Ne(f.State, string(Retained))).OrderBy(orm.Asc(f.ID))))).All(ctx, tx)
		},
		Identity: func(_ *extensions.Registry, owner extensions.OwnerName, scope string, row store.FileIndex) (model.Identity, error) {
			if row.Owner != string(owner) || row.Scope != scope {
				return model.Identity{}, invalid()
			}
			if _, err := m.validateIndex(row); err != nil {
				return model.Identity{}, err
			}
			return row.Identity.Decode()
		},
		Key: func(row store.FileIndex) string { return row.ID.String() }, SubjectKey: func(row store.FileIndex) string { return row.SubjectKey },
		Delete: func(ctx context.Context, tx *database.Tx, row store.FileIndex) error {
			if scheduled == nil {
				return invalid()
			}
			if row.State == string(Writing) || row.State == string(Uncertain) {
				return attachmentFailure(fault.Conflict, "orphaned upload requires writer and storage settlement")
			}
			now, err := m.store.Now()
			if err != nil {
				return err
			}
			if _, err := orm.Update(ctx, tx, store.Files.Query(), store.Files.Key(), row.ID, orm.Set(store.Files.State, string(CleanupPending)), orm.Set(store.Files.UpdatedAt, now)); err != nil {
				return err
			}
			if err := queue.enqueue(ctx, tx, operationID(row.ID)); err != nil {
				return err
			}
			*scheduled = append(*scheduled, row.ID)
			return nil
		},
	}
}

// Undeclared lists stored names that no current registration declares.
type Undeclared = extensionmaintenance.Undeclared

// InspectUndeclared lists stored collection names in owner's current scope
// that no collection registered with m declares, in any journal state, for
// example after renaming a slot field without pinning its stored name. It
// reads names only and modifies no row or object.
func InspectUndeclared(ctx context.Context, m *Manager, owner extensions.OwnerName) (Undeclared, error) {
	if err := m.Validate(); err != nil {
		return Undeclared{}, err
	}
	return extensionmaintenance.InspectUndeclared(ctx, m.store, owner, func(ctx context.Context, tx *database.Tx, scope string, limit int) ([]string, error) {
		f := store.Files
		return rows.Read(rows.Distinct(rows.SelectValue(store.Files.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope)).OrderBy(orm.Asc(f.Collection)).Limit(limit), f.Collection))).All(ctx, tx)
	}, func(scope, name string) bool {
		_, declared := m.collections[extensions.Digest(scope, name)]
		return declared
	})
}
