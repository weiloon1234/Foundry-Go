package tenantqueries_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"foundry.test/consumer/tenantqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

const (
	alpha tenantqueries.TenantID = "alpha"
	beta  tenantqueries.TenantID = "beta"
)

func tenantDB(t *testing.T, options ...database.Option) *database.DB {
	t.Helper()
	db := pgtest.Isolate(t).Open(t, options...)
	for _, ddl := range []string{
		`CREATE TABLE tenant_documents(id uuid PRIMARY KEY, tenant_id text NOT NULL, title text NOT NULL, published boolean NOT NULL, views bigint NOT NULL, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL, deleted_at timestamptz)`,
		`CREATE UNIQUE INDEX tenant_documents_title ON tenant_documents(tenant_id, title) WHERE deleted_at IS NULL`,
		`CREATE TABLE tenant_tags(code text PRIMARY KEY, name text NOT NULL)`,
		`CREATE TABLE tenant_document_tags(id uuid PRIMARY KEY, document_id uuid NOT NULL REFERENCES tenant_documents(id), tag_code text NOT NULL REFERENCES tenant_tags(code), weight bigint NOT NULL, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL)`,
	} {
		if _, err := db.Exec(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func seedDocument(t *testing.T, db *database.DB, tenant tenantqueries.TenantID, title string, published bool) tenantqueries.Document {
	t.Helper()
	document, err := orm.Insert(t.Context(), db, tenantqueries.Documents.Table, orm.Set(tenantqueries.Documents.TenantID, tenant), orm.Set(tenantqueries.Documents.Title, title), orm.Set(tenantqueries.Documents.Published, published), orm.Set(tenantqueries.Documents.Views, 1))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func titles(t *testing.T, documents []tenantqueries.Document) []string {
	t.Helper()
	result := make([]string, len(documents))
	for i, document := range documents {
		result[i] = document.Title
	}
	slices.Sort(result)
	return result
}

func TestGlobalScopesFollowTheRequestTenant(t *testing.T) {
	db := tenantDB(t)
	seedDocument(t, db, alpha, "alpha-live", true)
	seedDocument(t, db, alpha, "alpha-draft", false)
	seedDocument(t, db, beta, "beta-live", true)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	q := tenantqueries.Documents.Query()

	documents, err := orm.All(ctx, db, q)
	if err != nil || !slices.Equal(titles(t, documents), []string{"alpha-live"}) {
		t.Fatal("tenant and published scopes not applied", titles(t, documents), err)
	}
	if _, err := orm.All(t.Context(), db, q); !errors.Is(err, fault.Invalid) {
		t.Fatal("a request without a tenant read documents", err)
	}
	drafts, err := orm.All(ctx, db, orm.WithoutGlobalScope(q, tenantqueries.ORMPublishedScope))
	if err != nil || !slices.Equal(titles(t, drafts), []string{"alpha-draft", "alpha-live"}) {
		t.Fatal("published scope removal", titles(t, drafts), err)
	}
	everything, err := orm.Count(t.Context(), db, orm.WithoutGlobalScopes(q))
	if err != nil || everything != 3 {
		t.Fatal("removing every scope", everything, err)
	}
	if count, err := orm.Count(tenantqueries.WithTenant(t.Context(), beta), db, q); err != nil || count != 1 {
		t.Fatal("a reused query kept another request's tenant", count, err)
	}
	page, err := orm.Paginate(ctx, db, orm.WithoutGlobalScope(q, tenantqueries.ORMPublishedScope), orm.PageRequest{Number: 1, Size: 1})
	if err != nil || page.Total != 2 || len(page.Items) != 1 {
		t.Fatal("pagination ignored scopes", page.Total, err)
	}
	var chunked []tenantqueries.Document
	err = orm.Chunk(ctx, db, orm.WithoutGlobalScope(q, tenantqueries.ORMPublishedScope), 1, func(batch []tenantqueries.Document) error {
		chunked = append(chunked, batch...)
		return nil
	})
	if err != nil || len(chunked) != 2 {
		t.Fatal("chunking ignored scopes", len(chunked), err)
	}

	// Relation targets keep their own scopes, including in WhereHas subqueries.
	if _, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), "go"), orm.Set(tenantqueries.Tags.Name, "Go")); err != nil {
		t.Fatal(err)
	}
	tag := tenantqueries.TagLinks
	betaDocument, err := orm.First(tenantqueries.WithTenant(t.Context(), beta), db, q)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := betaDocument.Get()
	if _, err := orm.AttachMany(tenantqueries.WithTenant(t.Context(), beta), db, tenantqueries.DocumentLinks, stored, []tenantqueries.Tag{{Code: "go"}}, orm.Set(tenantqueries.DocumentTags.Weight, 1)); err != nil {
		t.Fatal(err)
	}
	tagged, err := orm.Count(ctx, db, tenantqueries.Tags.Query().Where(orm.Has(tag)))
	if err != nil || tagged != 0 {
		t.Fatal("WhereHas crossed the tenant scope", tagged, err)
	}
	if tagged, err := orm.Count(tenantqueries.WithTenant(t.Context(), beta), db, tenantqueries.Tags.Query().Where(orm.Has(tag))); err != nil || tagged != 1 {
		t.Fatal("WhereHas lost the target", tagged, err)
	}
	loaded, err := orm.All(ctx, db, tenantqueries.Tags.Query().With(tag))
	if err != nil || len(loaded) != 1 {
		t.Fatal(err)
	}
	if links, _ := loaded[0].Documents.Get(); len(links) != 0 {
		t.Fatal("eager loading crossed the tenant scope")
	}
}

func TestSetBasedWritesRespectScopesAndSoftDeletes(t *testing.T) {
	db := tenantDB(t)
	seedDocument(t, db, alpha, "a1", true)
	seedDocument(t, db, alpha, "a2", true)
	seedDocument(t, db, alpha, "a3", false)
	seedDocument(t, db, beta, "b1", true)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	q := tenantqueries.Documents.Query()
	f := tenantqueries.Documents

	updated, err := orm.UpdateAll(ctx, db, q, orm.Set(tenantqueries.Documents.Views, 10))
	if err != nil || updated != 2 {
		t.Fatal("UpdateAll", updated, err)
	}
	adjusted, err := orm.UpdateAll(ctx, db, q.Where(orm.Eq(f.Title, "a1")), orm.Increment(f.Views, 5), orm.Set(f.Title, "a1-hot"))
	if err != nil || adjusted != 1 {
		t.Fatal("Increment", adjusted, err)
	}
	if _, err := orm.UpdateAll(ctx, db, q, orm.Decrement(f.Views, 1)); err != nil {
		t.Fatal(err)
	}
	documents, err := orm.All(ctx, db, q.OrderBy(orm.Asc(f.Title)))
	if err != nil || len(documents) != 2 || documents[0].Title != "a1-hot" || documents[0].Views != 14 || documents[1].Views != 9 || !documents[0].UpdatedAt.After(documents[0].CreatedAt) {
		t.Fatal("adjusted values or managed timestamps", documents, err)
	}
	others, err := orm.All(t.Context(), db, orm.WithoutGlobalScopes(q).Where(orm.Eq(f.TenantID, beta)))
	if err != nil || len(others) != 1 || others[0].Views != 1 {
		t.Fatal("set-based write crossed the tenant scope", others, err)
	}
	deleted, err := orm.DeleteAll(ctx, db, q)
	if err != nil || deleted != 2 {
		t.Fatal("DeleteAll", deleted, err)
	}
	if trashed, err := orm.Count(ctx, db, q.OnlyTrashed()); err != nil || trashed != 2 {
		t.Fatal("DeleteAll did not soft-delete", trashed, err)
	}
	removed, err := orm.ForceDeleteAll(ctx, db, orm.WithoutGlobalScope(q.WithTrashed(), tenantqueries.ORMPublishedScope), tenantqueries.Documents.Soft)
	if err != nil || removed != 3 {
		t.Fatal("ForceDeleteAll", removed, err)
	}
	if remaining, err := orm.Count(t.Context(), db, orm.WithoutGlobalScopes(q).WithTrashed()); err != nil || remaining != 1 {
		t.Fatal("ForceDeleteAll crossed the tenant scope", remaining, err)
	}
}

func TestLookupDefaultsComeFromFiltersAndScopes(t *testing.T) {
	db := tenantDB(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	f := tenantqueries.Documents
	lookup := tenantqueries.Documents.Query().Where(orm.Eq(f.Title, "welcome"))
	created, err := orm.FirstOrCreate(ctx, db, lookup, orm.Set(tenantqueries.Documents.Views, 0))
	if err != nil || created.Title != "welcome" || created.TenantID != alpha || !created.Published {
		t.Fatal("lookup equalities and scopes did not default the draft", created, err)
	}
	again, err := orm.CreateOrFirst(ctx, db, lookup, orm.Set(tenantqueries.Documents.Views, 0))
	if err != nil || again.ID != created.ID {
		t.Fatal("CreateOrFirst did not resolve the unique conflict", again, err)
	}
	updated, err := orm.UpdateOrCreate(ctx, db, lookup, []orm.Assignment[tenantqueries.Document]{orm.Set(tenantqueries.Documents.Views, 0)},
		func(_ context.Context, _ *database.Tx, current tenantqueries.Document) ([]orm.Assignment[tenantqueries.Document], error) {
			return []orm.Assignment[tenantqueries.Document]{orm.Set(tenantqueries.Documents.Views, current.Views+1)}, nil
		})
	if err != nil || updated.ID != created.ID || updated.Views != 1 {
		t.Fatal("UpdateOrCreate", updated, err)
	}
}

func tenantDBWithStatementCount(t *testing.T) (*database.DB, *atomic.Int64) {
	t.Helper()
	var statements atomic.Int64
	db := tenantDB(t, database.WithQueryObserver(func(context.Context, database.QueryEvent) {
		statements.Add(1)
	}))
	return db, &statements
}

func requirePivotDraftRefused(t *testing.T, statements *atomic.Int64, column string, run func() error) {
	t.Helper()
	before := statements.Load()
	err := run()
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "sets its endpoint keys from the selected models") || !strings.Contains(err.Error(), column) {
		t.Fatal("endpoint draft was not rejected with the column diagnostic", err)
	}
	if count := statements.Load() - before; count != 0 {
		t.Fatal("rejected endpoint draft ran statements", count)
	}
}

func TestPivotWritesRejectExplicitDraftKeysThatLinkAnotherTarget(t *testing.T) {
	db, statements := tenantDBWithStatementCount(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	document := seedDocument(t, db, alpha, "guide", true)
	tags := make([]tenantqueries.Tag, 0, 3)
	for _, code := range []tenantqueries.TagCode{"a", "b", "c"} {
		tag, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), code), orm.Set(tenantqueries.Tags.Name, string(code)))
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	link := tenantqueries.DocumentLinks
	linked := func() []tenantqueries.TagCode {
		pivots, err := orm.All(t.Context(), db, tenantqueries.DocumentTags.Query().OrderBy(orm.Asc(tenantqueries.DocumentTags.TagCode)))
		if err != nil {
			t.Fatal(err)
		}
		codes := make([]tenantqueries.TagCode, len(pivots))
		for i, pivot := range pivots {
			codes[i] = pivot.TagCode
		}
		return codes
	}
	fields := tenantqueries.DocumentTags
	draft := []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(fields.Weight, 1)}
	if _, err := orm.Sync(ctx, db, link, document, tags[:1], draft, nil); err != nil {
		t.Fatal(err)
	}
	wrongTarget := append(slices.Clone(draft), orm.Set(fields.TagCode, tags[2].Code))
	matchingTarget := append(slices.Clone(draft), orm.Set(fields.TagCode, tags[1].Code))
	for _, c := range []struct {
		name, column string
		run          func() error
	}{
		{"Sync", "tag_code", func() error {
			_, err := orm.Sync(ctx, db, link, document, tags[1:2], wrongTarget, nil)
			return err
		}},
		{"SyncWithoutDetaching", "tag_code", func() error {
			_, err := orm.SyncWithoutDetaching(ctx, db, link, document, tags[1:2], wrongTarget, nil)
			return err
		}},
		{"AttachMany", "tag_code", func() error {
			_, err := orm.AttachMany(ctx, db, link, document, tags[1:2], matchingTarget...)
			return err
		}},
		{"Toggle", "tag_code", func() error {
			_, err := orm.Toggle(ctx, db, link, document, tags[:2], wrongTarget...)
			return err
		}},
		{"Attach", "document_id", func() error {
			_, err := orm.Attach(ctx, db, link, document, tags[1], orm.Set(fields.DocumentID, document.ID))
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			requirePivotDraftRefused(t, statements, c.column, c.run)
			if got := linked(); !slices.Equal(got, []tenantqueries.TagCode{"a"}) {
				t.Fatal("rejected create draft changed the links", got)
			}
		})
	}
	if _, err := orm.Sync(ctx, db, link, document, tags[:2], draft, nil); err != nil {
		t.Fatal("Sync rejected extra pivot columns", err)
	}
	if _, err := orm.AttachMany(ctx, db, link, document, tags[2:], draft...); err != nil {
		t.Fatal("AttachMany rejected extra pivot columns", err)
	}
	if got := linked(); !slices.Equal(got, []tenantqueries.TagCode{"a", "b", "c"}) {
		t.Fatal("derived keys produced unexpected links", got)
	}
}

func TestPivotSyncRejectsRetainedDraftThatLinksAnotherTarget(t *testing.T) {
	db, statements := tenantDBWithStatementCount(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	document := seedDocument(t, db, alpha, "retained link", true)
	var tags []tenantqueries.Tag
	for _, code := range []tenantqueries.TagCode{"a", "b"} {
		tag, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), code), orm.Set(tenantqueries.Tags.Name, string(code)))
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	link := tenantqueries.DocumentLinks
	f := tenantqueries.DocumentTags
	before, err := orm.Attach(ctx, db, link, document, tags[0], orm.Set(f.Weight, 1))
	if err != nil {
		t.Fatal(err)
	}
	wrongTarget := []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(f.TagCode, tags[1].Code), orm.Set(f.Weight, 2)}
	for _, c := range []struct {
		name, column string
		run          func() error
	}{
		{"Sync", "tag_code", func() error {
			_, err := orm.Sync(ctx, db, link, document, tags[:1], nil, wrongTarget)
			return err
		}},
		{"SyncWithoutDetaching", "tag_code", func() error {
			_, err := orm.SyncWithoutDetaching(ctx, db, link, document, tags[:1], nil, wrongTarget)
			return err
		}},
		{"UpdatePivot", "tag_code", func() error {
			_, err := orm.UpdatePivot(ctx, db, link, document, tags[0], orm.Set(f.TagCode, tags[0].Code), orm.Set(f.Weight, 2))
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			requirePivotDraftRefused(t, statements, c.column, c.run)
			rows, err := orm.All(ctx, db, f.Query().Where(orm.Eq(f.DocumentID, document.ID)))
			if err != nil || len(rows) != 1 || rows[0].ID != before.ID || rows[0].TagCode != tags[0].Code || rows[0].Weight != 1 {
				t.Fatal("rejected update draft changed the retained link", rows, err)
			}
		})
	}
	if changes, err := orm.Sync(ctx, db, link, document, tags[:1], nil, []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(f.Weight, 3)}); err != nil || len(changes.Updated) != 1 || changes.Updated[0].Weight != 3 {
		t.Fatal("Sync rejected an update retaining the original target", changes, err)
	}
	if changes, err := orm.Sync(ctx, db, link, document, tags[:1], nil, nil); err != nil || len(changes.Attached)+len(changes.Detached)+len(changes.Updated) != 0 {
		t.Fatal("no-op Sync changed the link", changes, err)
	}
}

func TestPivotSynchronizationReportsTypedChanges(t *testing.T) {
	db := tenantDB(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	document := seedDocument(t, db, alpha, "guide", true)
	tags := make([]tenantqueries.Tag, 0, 4)
	for _, code := range []tenantqueries.TagCode{"a", "b", "c", "d"} {
		tag, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), code), orm.Set(tenantqueries.Tags.Name, string(code)))
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	link := tenantqueries.DocumentLinks
	codes := func(pivots []tenantqueries.DocumentTag) []tenantqueries.TagCode {
		result := make([]tenantqueries.TagCode, len(pivots))
		for i, pivot := range pivots {
			result[i] = pivot.TagCode
		}
		slices.Sort(result)
		return result
	}
	draft := []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(tenantqueries.DocumentTags.Weight, 1)}

	changes, err := orm.Sync(ctx, db, link, document, tags[:2], draft, nil)
	if err != nil || !slices.Equal(codes(changes.Attached), []tenantqueries.TagCode{"a", "b"}) || len(changes.Detached) != 0 {
		t.Fatal("initial sync", changes, err)
	}
	changes, err = orm.Sync(ctx, db, link, document, tags[1:3], draft, []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(tenantqueries.DocumentTags.Weight, 5)})
	if err != nil || !slices.Equal(codes(changes.Attached), []tenantqueries.TagCode{"c"}) || !slices.Equal(codes(changes.Detached), []tenantqueries.TagCode{"a"}) ||
		!slices.Equal(codes(changes.Updated), []tenantqueries.TagCode{"b"}) || changes.Updated[0].Weight != 5 {
		t.Fatal("sync changes", changes, err)
	}
	changes, err = orm.SyncWithoutDetaching(ctx, db, link, document, tags[3:], draft, nil)
	if err != nil || !slices.Equal(codes(changes.Attached), []tenantqueries.TagCode{"d"}) || len(changes.Detached) != 0 {
		t.Fatal("sync without detaching", changes, err)
	}
	changes, err = orm.Toggle(ctx, db, link, document, []tenantqueries.Tag{tags[0], tags[3]}, draft...)
	if err != nil || !slices.Equal(codes(changes.Attached), []tenantqueries.TagCode{"a"}) || !slices.Equal(codes(changes.Detached), []tenantqueries.TagCode{"d"}) {
		t.Fatal("toggle", changes, err)
	}
	updated, err := orm.UpdatePivot(ctx, db, link, document, tags[0], orm.Set(tenantqueries.DocumentTags.Weight, 9))
	if err != nil || len(updated) != 1 || updated[0].Weight != 9 {
		t.Fatal("update existing pivot", updated, err)
	}
	if _, err := orm.UpdatePivot(ctx, db, link, document, tags[3], orm.Set(tenantqueries.DocumentTags.Weight, 9)); !errors.Is(err, database.NotFound) {
		t.Fatal("updating an absent link", err)
	}
	detached, err := orm.DetachMany(ctx, db, link, document, tags[:2])
	if err != nil || !slices.Equal(codes(detached), []tenantqueries.TagCode{"a", "b"}) {
		t.Fatal("detach many", detached, err)
	}
	attached, err := orm.AttachMany(ctx, db, link, document, []tenantqueries.Tag{tags[0], tags[0], tags[1]}, draft...)
	if err != nil || !slices.Equal(codes(attached), []tenantqueries.TagCode{"a", "b"}) {
		t.Fatal("attach many de-duplicates targets", attached, err)
	}
	all, err := orm.DetachAll(ctx, db, link, document)
	if err != nil || !slices.Equal(codes(all), []tenantqueries.TagCode{"a", "b", "c"}) {
		t.Fatal("detach all", all, err)
	}
	missing := tenantqueries.Tag{Code: "missing"}
	if _, err := orm.AttachMany(ctx, db, link, document, []tenantqueries.Tag{tags[0], missing}, draft...); !errors.Is(err, database.NotFound) {
		t.Fatal("a missing target attached", err)
	}
	if remaining, err := orm.Count(ctx, db, tenantqueries.DocumentTags.Query()); err != nil || remaining != 0 {
		t.Fatal("a failed attach was not atomic", remaining, err)
	}
	// Another tenant's document cannot be synchronized: its source is outside scope.
	other := seedDocument(t, db, beta, "other", true)
	if _, err := orm.Sync(ctx, db, link, other, tags[:1], draft, nil); !errors.Is(err, database.NotFound) {
		t.Fatal("synchronized another tenant's document", err)
	}
}
