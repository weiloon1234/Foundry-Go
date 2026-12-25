package tenantqueries

import (
	"context"
	"errors"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/model"
)

// doc-example:begin lock-then-check

// DeleteUntaggedDocument deletes a document only when it has no tags, and otherwise returns database.NotFound.
func DeleteUntaggedDocument(ctx context.Context, db *database.DB, id model.ID[Document]) error {
	return db.Transaction(ctx, func(tx *database.Tx) error {
		// The lock comes first. It waits for every transaction that is adding a tag to this document.
		if _, err := orm.RequireLocked(ctx, tx, orm.Lock(Documents.Query().Where(orm.Eq(Documents.Key(), id)))); err != nil {
			return err
		}
		// This statement starts after the wait, so its filter sees the tags that they committed.
		untagged := Documents.Query().Where(orm.Not(orm.Has(DocumentLinks)))
		_, err := orm.Delete(ctx, tx, untagged, Documents.Key(), id)
		return err
	})
}

// doc-example:end lock-then-check

// doc-example:begin refuse-stale-edit

// ErrDocumentChanged says that the document was saved again after the form had read it.
var ErrDocumentChanged = errors.New("document changed after it was read")

// RenameDocument saves a form. seen is the UpdatedAt of the document that the form showed.
func RenameDocument(ctx context.Context, db *database.DB, id model.ID[Document], seen time.Time, title string) (Document, error) {
	var saved Document
	err := db.Transaction(ctx, func(tx *database.Tx) error {
		current, err := orm.RequireLocked(ctx, tx, orm.Lock(Documents.Query().Where(orm.Eq(Documents.Key(), id))))
		if err != nil {
			return err
		}
		if !current.UpdatedAt.Equal(seen) {
			return ErrDocumentChanged
		}
		saved, err = orm.Update(ctx, tx, Documents.Query(), Documents.Key(), id, orm.Set(Documents.Title, title))
		return err
	})
	return saved, err
}

// doc-example:end refuse-stale-edit
