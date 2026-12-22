package translations

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/extensionrow"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Record contains a model-typed translation and its timestamps.
type Record[M any] struct {
	field            Name
	locale           i18n.LocaleID
	text             string
	created, updated temporal.DateTime
	_                [0]*M
}

// Field returns the translated field name.
func (r Record[M]) Field() Name { return r.field }

// Locale returns the translation locale.
func (r Record[M]) Locale() i18n.LocaleID { return r.locale }

// Text returns the translation text.
func (r Record[M]) Text() string { return r.text }

// CreatedAt returns the translation's creation timestamp.
func (r Record[M]) CreatedAt() temporal.DateTime { return r.created }

// UpdatedAt returns the translation's update timestamp.
func (r Record[M]) UpdatedAt() temporal.DateTime { return r.updated }

// Format writes a fixed label without exposing translation data.
func (Record[M]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("model translation record")) }

// MarshalJSON rejects direct JSON serialization of a translation record.
func (Record[M]) MarshalJSON() ([]byte, error) { return nil, invalid() }
func rowIdentity(row store.Translation) extensionrow.Identity {
	return extensionrow.Identity{Key: row.Key, Owner: row.Owner, Scope: row.Scope, SubjectKey: row.SubjectKey, Identity: row.Identity}
}
func validRow(row store.Translation) bool {
	return identifier.Semantic(row.Field) && i18n.LocaleID(row.Locale).Validate() == nil && validText(row.Value, MaxValueBytes)
}
func validateOwnerRow[M any, K comparable](rows extensionrow.Rows[M, K], row store.Translation) error {
	if !validRow(row) {
		return invalid()
	}
	return rows.Validate(rowIdentity(row), row.Field, row.Locale)
}

// validateOwnerIndex checks an ownership/index projection without its text.
func validateOwnerIndex[M any, K comparable](rows extensionrow.Rows[M, K], row store.TranslationIndex) error {
	if !identifier.Semantic(row.Field) || i18n.LocaleID(row.Locale).Validate() != nil {
		return invalid()
	}
	return rows.Validate(extensionrow.Identity{Key: row.Key, Owner: row.Owner, Scope: row.Scope, SubjectKey: row.SubjectKey, Identity: row.Identity}, row.Field, row.Locale)
}

// All deliberately includes retained translations for locales that are not in
// the catalog, and unregistered fields, for administrative migration. It
// requires an active owner and never bypasses the row/byte limits.
func All[M any, K comparable](ctx context.Context, m *Manager, owner extensions.Owner[M, K], reference model.Reference[M, K]) ([]Record[M], error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if err := owner.Check(m.store.Registry()); err != nil {
		return nil, err
	}
	var result []Record[M]
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		subject, err := owner.SubjectKey(reference)
		if err != nil {
			return err
		}
		active, _, err := owner.ActiveSubjects(ctx, tx, m.store.Registry(), []model.Reference[M, K]{reference})
		if err != nil {
			return err
		}
		if !active[subject] {
			return safeerror.Owned(string(database.NotFound), database.NotFound)
		}
		rows, err := extensionrow.For(owner, []model.Reference[M, K]{reference})
		if err != nil {
			return err
		}
		f := store.Translations
		bytes := 0
		return orm.Each(ctx, tx, store.Translations.Query().Where(orm.Eq(f.Scope, owner.Scope()), orm.Eq(f.SubjectKey, subject)).OrderBy(orm.Asc(f.Field), orm.Asc(f.Locale)).Limit(MaxRowsPerOwner+1), func(row store.Translation) error {
			bytes += len(row.Value)
			if len(result) >= MaxRowsPerOwner || bytes > MaxBatchBytes {
				return safeerror.NewFault(fault.Conflict, "translation result exceeds its row or byte limit")
			}
			if err := validateOwnerRow(rows, row); err != nil {
				return err
			}
			result = append(result, Record[M]{field: Name(row.Field), locale: i18n.LocaleID(row.Locale), text: row.Value, created: row.CreatedAt, updated: row.UpdatedAt})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// matchingKeys reads the bounded owner keys that Matching scopes, for one exact
// translation. The following model query owns fresh visibility and authorization
// constraints.
func (f Field[M, K]) matchingKeys(ctx context.Context, m *Manager, locale i18n.LocaleID, text string) ([]K, error) {
	if err := f.check(m); err != nil {
		return nil, err
	}
	if !validText(text, f.definition.options.MaxBytes) {
		return nil, invalid()
	}
	var keys []K
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		locales, err := i18n.SnapshotLocales(ctx, m.catalog)
		if err != nil {
			return err
		}
		if !locales.Contains(locale) {
			return invalid()
		}
		fields := store.Translations
		// The value hash index (000002_index_translation_values) serves the
		// equality; only ownership/index columns are selected, never the text.
		return rows.EachRead(ctx, tx, rows.Read(store.TranslationsIndex(store.Translations.Query().Where(orm.Eq(fields.Scope, f.definition.owner.Scope()), orm.Eq(fields.Field, string(f.Name())), orm.Eq(fields.Locale, string(locale)), orm.Eq(fields.Value, text)).OrderBy(orm.Asc(fields.KeyColumn)).Limit(querycore.MaxIdentityBatch+1))), func(row store.TranslationIndex) error {
			if len(keys) >= querycore.MaxIdentityBatch {
				return safeerror.NewFault(fault.Conflict, "translation matching scope exceeds its limit")
			}
			if err := validateOwnerIndex(extensionrow.Unknown(f.definition.owner), row); err != nil {
				return err
			}
			identity, err := row.Identity.Decode()
			if err != nil {
				return err
			}
			ref, err := f.definition.owner.Parse(identity)
			if err != nil {
				return err
			}
			keys = append(keys, ref.Key())
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

// Clear clears this field's translations for the owner in a write transaction.
// With an error, the count is 0 unless the error confirms the commit.
func (f Field[M, K]) Clear(ctx context.Context, m *Manager, reference model.Reference[M, K]) (int, error) {
	if err := f.check(m); err != nil {
		return 0, err
	}
	count := 0
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		count = 0
		var err error
		count, err = f.clear(ctx, tx, m, reference)
		return err
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return count, err
}

// clear removes every locale of the field after locking the owner in tx.
func (f Field[M, K]) clear(ctx context.Context, tx *database.Tx, m *Manager, reference model.Reference[M, K]) (int, error) {
	subject, err := f.definition.owner.Lock(ctx, tx, m.store.Registry(), reference)
	if err != nil {
		return 0, err
	}
	fields := store.Translations
	return deleteRows(ctx, tx, store.Translations.Query().Where(orm.Eq(fields.Scope, subject.Scope), orm.Eq(fields.SubjectKey, subject.Key), orm.Eq(fields.Field, string(f.Name()))))
}

// DeleteAll locks the owner and deletes all its translations in a write
// transaction. With an error, the count is 0 unless the error confirms the
// commit.
func DeleteAll[M any, K comparable](ctx context.Context, m *Manager, owner extensions.Owner[M, K], reference model.Reference[M, K]) (int, error) {
	if err := m.Validate(); err != nil {
		return 0, err
	}
	count := 0
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		count = 0
		subject, err := owner.Lock(ctx, tx, m.store.Registry(), reference)
		if err != nil {
			return err
		}
		count, err = deleteSubject(ctx, tx, subject)
		return err
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return count, err
}
func deleteSubject(ctx context.Context, tx *database.Tx, subject extensions.Subject) (int, error) {
	f := store.Translations
	return deleteRows(ctx, tx, store.Translations.Query().Where(orm.Eq(f.Scope, subject.Scope), orm.Eq(f.SubjectKey, subject.Key)))
}

// deleteRows removes every row selected by q in one set-based DELETE USING,
// without hydrating translation text or issuing one statement per row. Callers
// lock the owner first (or run after its deletion); per-owner rows are bounded
// by MaxRowsPerOwner at write time.
func deleteRows(ctx context.Context, tx *database.Tx, q orm.Query[store.Translation]) (int, error) {
	count, err := rows.DeleteUsing(q, rows.From(q)).Match(rows.MatchSource(store.Translations.KeyColumn, expr.Value(store.Translations.KeyColumn))).Exec(ctx, tx)
	if err != nil {
		return 0, err
	}
	return int(count), nil
}

// Cleanup cleans up an owner's translations for delete or force-delete operations; soft deletion
// retains them and returns nil. For the other two, call it in the deleting transaction after the
// owner row is gone: an owner that still exists fails with fault.Conflict.
func Cleanup[M any, K comparable](ctx context.Context, tx *database.Tx, m *Manager, owner extensions.Owner[M, K], reference model.Reference[M, K], operation lifecycle.Operation) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if err := owner.Check(m.store.Registry()); err != nil {
		return err
	}
	if operation == lifecycle.SoftDelete {
		return nil
	}
	if operation != lifecycle.Delete && operation != lifecycle.ForceDelete {
		return invalid()
	}
	subject, err := owner.Subject(reference)
	if err != nil {
		return err
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return err
	}
	return cleanupSubject(ctx, tx, m, owner.Name(), subject, identity)
}

// CleanupIdentity is Cleanup for an owner known by its registered name and
// persisted identity, such as a durable cleanup job's request. It joins tx and
// rejects an owner that still exists.
func CleanupIdentity(ctx context.Context, tx *database.Tx, m *Manager, owner extensions.OwnerName, identity model.Identity) error {
	if err := m.Validate(); err != nil {
		return err
	}
	subject, err := m.store.Registry().Subject(owner, identity)
	if err != nil {
		return err
	}
	return cleanupSubject(ctx, tx, m, owner, subject, identity)
}
func cleanupSubject(ctx context.Context, tx *database.Tx, m *Manager, owner extensions.OwnerName, subject extensions.Subject, identity model.Identity) error {
	return m.store.Join(ctx, tx, func(ctx context.Context, tx *database.Tx) error {
		retained, err := m.store.Registry().RetainedSubjects(ctx, tx, owner, []model.Identity{identity})
		if err != nil {
			return err
		}
		if retained[subject.Key] {
			return safeerror.NewFault(fault.Conflict, "translation cleanup requires a deleted owner")
		}
		_, err = deleteSubject(ctx, tx, subject)
		return err
	})
}
