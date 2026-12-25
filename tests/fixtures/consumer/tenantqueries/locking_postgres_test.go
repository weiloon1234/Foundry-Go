package tenantqueries_test

import (
	"context"
	"errors"
	"testing"

	"foundry.test/consumer/tenantqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

// The recipe of the guide sees a tag that another transaction adds while it runs, also when
// that transaction takes no lock itself and only the foreign key refers to the document.
func TestDeleteUntaggedDocumentSeesATagAddedAtTheSameTime(t *testing.T) {
	links := tenantqueries.DocumentTags
	for name, add := range map[string]func(context.Context, *database.Tx, tenantqueries.Document, tenantqueries.Tag) error{
		"attach": func(ctx context.Context, tx *database.Tx, document tenantqueries.Document, tag tenantqueries.Tag) error {
			_, err := orm.Attach(ctx, tx, tenantqueries.DocumentLinks, document, tag, orm.Set(links.Weight, 1))
			return err
		},
		"insert": func(ctx context.Context, tx *database.Tx, document tenantqueries.Document, tag tenantqueries.Tag) error {
			_, err := orm.Insert(ctx, tx, links.Table, orm.Set(links.DocumentID, document.ID), orm.Set(links.TagCode, tag.Code), orm.Set(links.Weight, 1))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := tenantDB(t)
			ctx := tenantqueries.WithTenant(t.Context(), alpha)
			document := seedDocument(t, db, alpha, "free", true)
			tag, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), "go"), orm.Set(tenantqueries.Tags.Name, "Go"))
			if err != nil {
				t.Fatal(err)
			}
			deleted := make(chan error, 1)
			if err := db.Transaction(ctx, func(tx *database.Tx) error {
				if err := add(ctx, tx, document, tag); err != nil {
					return err
				}
				go func() { deleted <- tenantqueries.DeleteUntaggedDocument(ctx, db, document.ID) }()
				return waitUntilBlocking(ctx, tx)
			}); err != nil {
				t.Fatal("the deletion did not wait for the new tag", err)
			}
			if err := <-deleted; !errors.Is(err, database.NotFound) {
				t.Fatal("a tagged document was deleted", err)
			}
			if _, err := orm.RequireKey(ctx, db, tenantqueries.Documents.Table, document.ID); err != nil {
				t.Fatal("the document is gone", err)
			}
		})
	}
	db := tenantDB(t)
	document := seedDocument(t, db, alpha, "free", true)
	if err := tenantqueries.DeleteUntaggedDocument(tenantqueries.WithTenant(t.Context(), alpha), db, document.ID); err != nil {
		t.Fatal("a document without tags was kept", err)
	}
}

// Two people save the form of one document. The second save is refused and changes nothing.
func TestRenameDocumentRefusesAStaleEdit(t *testing.T) {
	db := tenantDB(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	seen := seedDocument(t, db, alpha, "old", true)
	first, err := tenantqueries.RenameDocument(ctx, db, seen.ID, seen.UpdatedAt, "first")
	if err != nil || first.Title != "first" {
		t.Fatal("a current edit was refused", first.Title, err)
	}
	if _, err := tenantqueries.RenameDocument(ctx, db, seen.ID, seen.UpdatedAt, "second"); !errors.Is(err, tenantqueries.ErrDocumentChanged) {
		t.Fatal("a stale edit was saved", err)
	}
	stored, err := orm.RequireKey(ctx, db, tenantqueries.Documents.Table, seen.ID)
	if err != nil || stored.Title != "first" {
		t.Fatal("the refused edit changed the document", stored.Title, err)
	}
	if again, err := tenantqueries.RenameDocument(ctx, db, seen.ID, stored.UpdatedAt, "second"); err != nil || again.Title != "second" {
		t.Fatal("an edit of the current document was refused", again.Title, err)
	}
}
