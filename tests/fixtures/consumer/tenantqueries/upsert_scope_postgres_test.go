package tenantqueries_test

import (
	"errors"
	"testing"

	"foundry.test/consumer/tenantqueries"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
)

// DO UPDATE never changes a conflicting row outside the destination's global
// scopes: a key shared across tenants cannot overwrite another tenant's row.
func TestUpsertDoUpdateStaysWithinGlobalScopes(t *testing.T) {
	db := tenantDB(t)
	mine := seedDocument(t, db, alpha, "mine", true)
	theirs := seedDocument(t, db, beta, "theirs", true)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	f := tenantqueries.Documents
	q := tenantqueries.Documents.Query()
	overwrite := func(id tenantqueries.Document, title string) []orm.Assignment[tenantqueries.Document] {
		return []orm.Assignment[tenantqueries.Document]{orm.Set(tenantqueries.Documents.Key(), id.ID), orm.Set(tenantqueries.Documents.TenantID, alpha), orm.Set(tenantqueries.Documents.Title, title), orm.Set(tenantqueries.Documents.Published, true), orm.Set(tenantqueries.Documents.Views, 0)}
	}
	policy := orm.OnConflict(orm.ConflictKey(f.Key())).DoUpdate(orm.ConflictIncoming(f.Title))

	updated, err := orm.Upsert(ctx, db, q, policy, overwrite(mine, "mine-renamed")...)
	if stored, ok := updated.Get(); err != nil || !ok || stored.Title != "mine-renamed" {
		t.Fatal("in-scope upsert", updated, err)
	}
	if _, err := orm.Upsert(ctx, db, q, policy, overwrite(theirs, "hijacked")...); !errors.Is(err, fault.Conflict) {
		t.Fatal("out-of-scope conflict was not reported", err)
	}
	if _, err := orm.UpsertMany(ctx, db, q, policy, [][]orm.Assignment[tenantqueries.Document]{overwrite(mine, "batch"), overwrite(theirs, "hijacked")}); !errors.Is(err, fault.Conflict) {
		t.Fatal("out-of-scope batch conflict was not reported", err)
	}
	stored, err := orm.All(t.Context(), db, orm.WithoutGlobalScopes(q).OrderBy(orm.Asc(f.Title)))
	if err != nil || len(stored) != 2 || stored[0].Title != "mine-renamed" || stored[1].Title != "theirs" || stored[1].TenantID != beta {
		t.Fatal("another tenant's row changed or the failed batch committed", stored, err)
	}
	// A user condition keeps its own semantics: a skipped update is an omitted result.
	skipped, err := orm.Upsert(ctx, db, q, policy.Where(orm.Gt(f.Views, 100)), overwrite(mine, "never")...)
	if err != nil || skipped.IsSet() {
		t.Fatal("conditional upsert", skipped, err)
	}
}

// docs/guides/model-soft-deletes.md: "Visibility applies to reads, counts,
// aggregates, relations, source queries and writes." A default upsert whose key
// conflicts with a soft-deleted row fails with fault.Conflict and leaves the
// row unchanged (docs/guides/model-upserts.md).
func TestUpsertDoUpdateNeverTouchesSoftDeletedRows(t *testing.T) {
	db := tenantDB(t)
	document := seedDocument(t, db, alpha, "doomed", true)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	f := tenantqueries.Documents
	q := tenantqueries.Documents.Query()
	if deleted, err := orm.DeleteAll(ctx, db, q.Where(orm.Eq(f.Key(), document.ID))); err != nil || deleted != 1 {
		t.Fatal("soft delete", deleted, err)
	}
	policy := orm.OnConflict(orm.ConflictKey(f.Key())).DoUpdate(orm.ConflictIncoming(f.Views))
	got, err := orm.Upsert(ctx, db, q, policy, orm.Set(f.Key(), document.ID), orm.Set(f.TenantID, alpha), orm.Set(f.Title, "doomed"), orm.Set(f.Published, true), orm.Set(f.Views, 99))
	if !errors.Is(err, fault.Conflict) {
		t.Fatal("expected an out-of-scope conflict", err)
	}
	if stored, ok := got.Get(); ok {
		t.Fatal("upsert returned a soft-deleted row", stored)
	}
	trashed, err := orm.All(ctx, db, q.OnlyTrashed())
	if err != nil || len(trashed) != 1 || trashed[0].Views != 1 {
		t.Fatal("soft-deleted row was updated", trashed, err)
	}
}

func TestUpsertDoUpdateHonorsExplicitTrashedVisibility(t *testing.T) {
	db := tenantDB(t)
	active := seedDocument(t, db, alpha, "active", true)
	deleted := seedDocument(t, db, alpha, "deleted", true)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	f := tenantqueries.Documents
	q := f.Query()
	if count, err := orm.DeleteAll(ctx, db, q.Where(orm.Eq(f.Key(), deleted.ID))); err != nil || count != 1 {
		t.Fatal("soft delete", count, err)
	}
	policy := orm.OnConflict(orm.ConflictKey(f.Key())).DoUpdate(orm.ConflictIncoming(f.Views))
	upsert := func(query orm.Query[tenantqueries.Document], doc tenantqueries.Document, views int64) {
		t.Helper()
		got, err := orm.Upsert(ctx, db, query, policy, orm.Set(f.Key(), doc.ID), orm.Set(f.TenantID, alpha), orm.Set(f.Title, doc.Title), orm.Set(f.Published, true), orm.Set(f.Views, views))
		if row, ok := got.Get(); err != nil || !ok || row.ID != doc.ID || row.Views != views {
			t.Fatal("upsert did not update the visible conflict row", got, err)
		}
	}
	upsert(q.WithTrashed(), active, 2)
	upsert(q.WithTrashed(), deleted, 3)
	upsert(q.OnlyTrashed(), deleted, 4)
	got, err := orm.Upsert(ctx, db, q.OnlyTrashed(), policy, orm.Set(f.Key(), active.ID), orm.Set(f.TenantID, alpha), orm.Set(f.Title, active.Title), orm.Set(f.Published, true), orm.Set(f.Views, 99))
	if !errors.Is(err, fault.Conflict) || got.IsSet() {
		t.Fatal("OnlyTrashed did not skip the active row", got, err)
	}
	activeRows, err := orm.All(ctx, db, q)
	if err != nil || len(activeRows) != 1 || activeRows[0].ID != active.ID || activeRows[0].Views != 2 {
		t.Fatal("active row persisted incorrectly", activeRows, err)
	}
	trashedRows, err := orm.All(ctx, db, q.OnlyTrashed())
	if err != nil || len(trashedRows) != 1 || trashedRows[0].ID != deleted.ID || trashedRows[0].Views != 4 {
		t.Fatal("trashed row persisted incorrectly", trashedRows, err)
	}
}
