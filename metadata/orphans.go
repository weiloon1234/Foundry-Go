package metadata

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/internal/extensionmaintenance"
	"github.com/weiloon1234/Foundry-Go/internal/extensionrow"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Cursor resumes a bounded scan for this feature and registered owner. It is
// not a capability or a stable snapshot across separate pages.
type Cursor = extensionmaintenance.Cursor

// Orphan identifies an inspected metadata row whose owner is no longer retained.
type Orphan struct {
	Key  string `json:"key"`
	Name Name   `json:"name"`
}

// OrphanPage contains orphan matches, the number of rows scanned and a continuation cursor.
type OrphanPage struct {
	Orphans []Orphan
	Scanned int
	Next    Cursor
}

// InspectOrphans never deletes. The limit bounds scanned rows, not matches, so
// sparse orphan sets cannot repeatedly starve later rows.
func InspectOrphans(ctx context.Context, m *Manager, owner extensions.OwnerName, cursor Cursor, limit int) (OrphanPage, error) {
	if err := m.Validate(); err != nil {
		return OrphanPage{}, err
	}
	page, err := extensionmaintenance.Inspect(ctx, m.store, owner, cursor, limit, orphanTable())
	if err != nil {
		return OrphanPage{}, err
	}
	result := OrphanPage{Scanned: page.Scanned, Next: page.Next}
	for _, row := range page.Rows {
		result.Orphans = append(result.Orphans, Orphan{Key: row.Key, Name: Name(row.Name)})
	}
	return result, nil
}

// PruneOrphans locks exact inspected row keys and rechecks current owners,
// including soft-deleted models. Existing and foreign rows remain untouched.
// With an error, the count is 0 unless the error confirms the commit.
func PruneOrphans(ctx context.Context, m *Manager, owner extensions.OwnerName, keys []string) (int, error) {
	if err := m.Validate(); err != nil {
		return 0, err
	}
	return extensionmaintenance.Prune(ctx, m.store, owner, keys, orphanTable())
}
func rowIdentity(row store.Meta) extensionrow.Identity {
	return extensionrow.Identity{Key: row.Key, Owner: row.Owner, Scope: row.Scope, SubjectKey: row.SubjectKey, Identity: row.Identity}
}
func maintenanceIdentity(registry *extensions.Registry, owner extensions.OwnerName, scope string, row store.MetaIndex) (model.Identity, error) {
	if !identifier.Semantic(row.Name) || row.Version == 0 {
		return model.Identity{}, invalid()
	}
	return extensionrow.Restore(registry, owner, scope, extensionrow.Identity{Key: row.Key, Owner: row.Owner, Scope: row.Scope, SubjectKey: row.SubjectKey, Identity: row.Identity}, row.Name)
}
func orphanTable() extensionmaintenance.Table[store.MetaIndex] {
	return extensionmaintenance.Table[store.MetaIndex]{
		Name: "metadata",
		Scan: func(ctx context.Context, tx *database.Tx, owner extensions.OwnerName, scope, after string, limit int) ([]store.MetaIndex, error) {
			f := store.Metadata
			q := store.Metadata.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope)).OrderBy(orm.Asc(f.KeyColumn)).Limit(limit)
			if after != "" {
				q = q.Where(orm.Gt(f.KeyColumn, after))
			}
			return rows.Read(store.MetadataIndex(q)).All(ctx, tx)
		},
		Lock: func(ctx context.Context, tx *database.Tx, owner extensions.OwnerName, scope string, keys []string) ([]store.MetaIndex, error) {
			f := store.Metadata
			return rows.ForUpdate(rows.Read(store.MetadataIndex(store.Metadata.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope), orm.In(f.KeyColumn, keys...)).OrderBy(orm.Asc(f.KeyColumn))))).All(ctx, tx)
		},
		Identity: maintenanceIdentity,
		Key:      func(row store.MetaIndex) string { return row.Key }, SubjectKey: func(row store.MetaIndex) string { return row.SubjectKey },
		Delete: func(ctx context.Context, tx *database.Tx, row store.MetaIndex) error {
			_, err := orm.Delete(ctx, tx, store.Metadata.Query(), store.Metadata.Key(), row.Key)
			return err
		},
	}
}

// StaleRow is one metadata row recorded under an earlier scope of its owner and
// its key in the owner's current scope. RescopePage lists rows inspected or
// moved; Conflicts are stale rows whose current-scope key already exists.
type StaleRow = extensionmaintenance.Stale

// RescopePage reports a bounded stale-scope inspection or move, including conflicts and continuation.
type RescopePage = extensionmaintenance.RescopePage

// InspectStale lists, without writing, rows whose owner column names this
// registered owner but whose scope is not the owner's current scope. They are
// invisible to ordinary reads, typically after an owner table was renamed
// without declaring extensions.OwnerOptions.StorageModel; declare the old name
// in OwnerOptions.PreviousModels to adopt them. Conflicts, Missing subjects and
// Undeclared models are reported and left in place.
func InspectStale(ctx context.Context, m *Manager, owner extensions.OwnerName, cursor Cursor, limit int) (RescopePage, error) {
	if err := m.Validate(); err != nil {
		return RescopePage{}, err
	}
	return extensionmaintenance.Rescope(ctx, m.store, owner, cursor, limit, false, rescopeTable())
}

// Rescope moves one bounded page of stale rows into the owner's current scope,
// preserving name, version, value and creation time. Each row is verified and
// locked first; a conflicting current-scope row is never overwritten. With an
// error, the moved page is returned only when the error confirms the commit.
func Rescope(ctx context.Context, m *Manager, owner extensions.OwnerName, cursor Cursor, limit int) (RescopePage, error) {
	if err := m.Validate(); err != nil {
		return RescopePage{}, err
	}
	return extensionmaintenance.Rescope(ctx, m.store, owner, cursor, limit, true, rescopeTable())
}
func rescopeTable() extensionmaintenance.RescopeTable[store.MetaIndex] {
	return extensionmaintenance.RescopeTable[store.MetaIndex]{
		Name: "metadata.rescope",
		Scan: func(ctx context.Context, tx *database.Tx, owner extensions.OwnerName, current, after string, limit int, lock bool) ([]store.MetaIndex, error) {
			f := store.Metadata
			q := store.Metadata.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Ne(f.Scope, current)).OrderBy(orm.Asc(f.KeyColumn)).Limit(limit)
			if after != "" {
				q = q.Where(orm.Gt(f.KeyColumn, after))
			}
			if lock {
				return rows.ForUpdate(rows.Read(store.MetadataIndex(q))).All(ctx, tx)
			}
			return rows.Read(store.MetadataIndex(q)).All(ctx, tx)
		},
		Row: func(row store.MetaIndex) (extensionrow.Identity, []string) {
			return extensionrow.Identity{Key: row.Key, Owner: row.Owner, Scope: row.Scope, SubjectKey: row.SubjectKey, Identity: row.Identity}, []string{row.Name}
		},
		Exists: func(ctx context.Context, tx *database.Tx, key string) (bool, error) {
			f := store.Metadata
			return orm.Exists(ctx, tx, store.Metadata.Query().Where(orm.Eq(f.KeyColumn, key)))
		},
		Move: func(ctx context.Context, tx *database.Tx, row store.MetaIndex, subject extensions.Subject, key string) error {
			if !identifier.Semantic(row.Name) || row.Version == 0 {
				return invalid()
			}
			q := store.Metadata.Query()
			stored, err := orm.Require(ctx, tx, q.Where(orm.Eq(store.Metadata.Key(), row.Key)))
			if err != nil {
				return err
			}
			if _, err := orm.Delete(ctx, tx, q, store.Metadata.Key(), row.Key); err != nil {
				return err
			}
			_, err = orm.Insert(ctx, tx, store.Metadata.Table, orm.Set(store.Metadata.KeyColumn, key), orm.Set(store.Metadata.Owner, row.Owner), orm.Set(store.Metadata.Scope, subject.Scope), orm.Set(store.Metadata.SubjectKey, subject.Key), orm.Set(store.Metadata.Identity, subject.Identity), orm.Set(store.Metadata.Name, stored.Name), orm.Set(store.Metadata.Version, stored.Version), orm.Set(store.Metadata.Value, stored.Value), orm.Set(store.Metadata.CreatedAt, stored.CreatedAt), orm.Set(store.Metadata.UpdatedAt, stored.UpdatedAt))
			return err
		},
	}
}

// Undeclared lists stored names that no current registration declares.
type Undeclared = extensionmaintenance.Undeclared

// InspectUndeclared lists stored key names in owner's current scope that no
// key registered with m declares, for example after renaming a slot field
// without pinning its stored name. It reads names only and modifies nothing.
func InspectUndeclared(ctx context.Context, m *Manager, owner extensions.OwnerName) (Undeclared, error) {
	if err := m.Validate(); err != nil {
		return Undeclared{}, err
	}
	return extensionmaintenance.InspectUndeclared(ctx, m.store, owner, func(ctx context.Context, tx *database.Tx, scope string, limit int) ([]string, error) {
		f := store.Metadata
		return rows.Read(rows.Distinct(rows.SelectValue(store.Metadata.Query().Where(orm.Eq(f.Owner, string(owner)), orm.Eq(f.Scope, scope)).OrderBy(orm.Asc(f.Name)).Limit(limit), f.Name))).All(ctx, tx)
	}, func(scope, name string) bool {
		_, declared := m.keys[extensions.Digest(scope, name)]
		return declared
	})
}
