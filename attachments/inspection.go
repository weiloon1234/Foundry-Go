package attachments

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/extensions"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Inspect is an administrative, read-only lookup of a durable upload operation.
// Ready confirms publication; cleanup/cleaned confirms retirement. A writing or
// uncertain state cannot establish that a remote storage request has settled.
func (m *Manager) Inspect(ctx context.Context, id OperationID) (ReconcileResult, error) {
	if err := m.Validate(); err != nil {
		return ReconcileResult{}, err
	}
	if id.IsZero() {
		return ReconcileResult{}, invalid()
	}
	var result ReconcileResult
	err := m.reads.Run(ctx, "attachment intent inspection", func(ctx context.Context) error {
		return m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
			row, err := orm.Require(ctx, tx, store.Files.Query().Where(orm.Eq(store.Files.Key(), fileID(id))))
			if err != nil {
				return err
			}
			if _, err := m.validateRow(row); err != nil {
				return err
			}
			result = status(row)
			return nil
		})
	})
	if err != nil {
		return ReconcileResult{}, err
	}
	return result, nil
}

// StorageCursor preserves the disk/owner/age policy and first-page cutoff.
// Listings are not transactional snapshots. Copy only a returned Next cursor.
type StorageCursor struct {
	disk       storage.DiskID
	scope      string
	minimumAge time.Duration
	cutoff     temporal.DateTime
	next       storage.Cursor
}

// IsZero reports whether no storage inspection continuation is set.
func (c StorageCursor) IsZero() bool { return c.disk == "" }

// StorageInspection selects a registered disk, owner scope, minimum age and bounded
// inspection page.
type StorageInspection struct {
	// Disk is the disk to list. It must be the disk of a collection registered with the manager.
	Disk storage.Declaration
	// Owner is the registered model extension owner whose framework key prefix is listed.
	Owner extensions.OwnerName
	// MinimumAge reports only objects at least this old when the first page was read. It is required, from one minute
	// to 365 days.
	MinimumAge time.Duration
	// Limit is the number of objects listed per page, from 1 to storage.MaxPageSize; zero is refused.
	Limit int
	// Cursor is zero for the first page, then the previous page's Next with the same Disk, Owner and MinimumAge.
	Cursor StorageCursor
}

// StorageOrphanPage reports untracked storage candidates for inspection; candidates do
// not authorize deletion.
type StorageOrphanPage struct {
	Candidates []storage.ObjectInfo
	// Unknown is the number of age-qualified untracked objects in this page.
	// Candidates contains their keys and metadata; sum Unknown across pages.
	Unknown int
	Scanned int
	Next    StorageCursor
}

// InspectStorage lists one bounded page under this owner's exact framework
// prefix on a registered collection disk, then checks both journals in two queries.
// Every journal state protects its object, including unsettled writes. Untracked
// candidates are inspection results only: their age never authorizes deletion.
func (m *Manager) InspectStorage(ctx context.Context, options StorageInspection) (StorageOrphanPage, error) {
	if err := m.Validate(); err != nil {
		return StorageOrphanPage{}, err
	}
	if options.Disk.Validate() != nil || options.MinimumAge < time.Minute || options.MinimumAge > 365*24*time.Hour || options.Limit < 1 || options.Limit > storage.MaxPageSize {
		return StorageOrphanPage{}, invalid()
	}
	scope, err := m.store.Registry().Scope(options.Owner)
	if err != nil {
		return StorageOrphanPage{}, err
	}
	registered := false
	for _, collection := range m.collections {
		if collection.policy.Disk.ID() == options.Disk.ID() {
			registered = true
			break
		}
	}
	if !registered {
		return StorageOrphanPage{}, invalid()
	}
	cursor := options.Cursor
	if !cursor.IsZero() && (cursor.disk != options.Disk.ID() || cursor.scope != scope || cursor.minimumAge != options.MinimumAge || cursor.next.IsZero()) {
		return StorageOrphanPage{}, invalid()
	}
	var result StorageOrphanPage
	err = m.reads.Run(ctx, "attachment storage inspection", func(ctx context.Context) error {
		disk, err := options.Disk.Resolve(m.disks)
		if err != nil {
			return err
		}
		prefix, err := storage.ParsePrefix(objectPrefix + scope + "/")
		if err != nil {
			return err
		}
		if cursor.IsZero() {
			now, err := m.store.Now()
			if err != nil {
				return err
			}
			cutoff, err := temporal.NewDateTime(now.UTC().Add(-options.MinimumAge))
			if err != nil {
				return err
			}
			cursor = StorageCursor{disk: options.Disk.ID(), scope: scope, minimumAge: options.MinimumAge, cutoff: cutoff}
		}
		page, err := disk.List(ctx, storage.ListOptions{Prefix: prefix, Limit: options.Limit, Cursor: cursor.next})
		if err != nil {
			return err
		}
		result.Scanned = len(page.Objects)
		keys := make([]string, len(page.Objects))
		for i, object := range page.Objects {
			keys[i] = object.Key.String()
		}
		referenced := make(map[string]objectReference, len(keys))
		if len(keys) > 0 {
			if err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
				var err error
				referenced, err = objectReferences(ctx, tx, options.Disk.ID(), keys)
				return err
			}); err != nil {
				return err
			}
		}
		for _, object := range page.Objects {
			if _, known := referenced[object.Key.String()]; !known && !object.Modified.UTC().After(cursor.cutoff.UTC()) {
				result.Candidates = append(result.Candidates, object)
				result.Unknown++
			}
		}
		if !page.Next.IsZero() {
			cursor.next = page.Next
			result.Next = cursor
		}
		return nil
	})
	if err != nil {
		return StorageOrphanPage{}, err
	}
	return result, nil
}
