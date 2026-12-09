package translations

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/extensionrow"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Assignment pairs a translated field with a locale and replacement text.
type Assignment[M any, K comparable] struct {
	field  Field[M, K]
	locale i18n.LocaleID
	text   string
}

// SetValue creates a typed field assignment for a locale and text.
func (f Field[M, K]) SetValue(locale i18n.LocaleID, text string) Assignment[M, K] {
	return Assignment[M, K]{field: f, locale: locale, text: text}
}

// Set sets this field's translation for an owner and locale.
func (f Field[M, K]) Set(ctx context.Context, m *Manager, owner model.Reference[M, K], locale i18n.LocaleID, text string) error {
	return Set(ctx, m, owner, f.SetValue(locale, text))
}

// SetIn sets this field's translation in the supplied transaction.
func (f Field[M, K]) SetIn(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], locale i18n.LocaleID, text string) error {
	return SetIn(ctx, tx, m, owner, f.SetValue(locale, text))
}

// Set atomically writes multiple registered fields/locales of the same typed
// owner. All declarations and values are validated before any write.
func Set[M any, K comparable](ctx context.Context, m *Manager, owner model.Reference[M, K], assignments ...Assignment[M, K]) error {
	return set(ctx, nil, m, owner, assignments)
}

// SetIn applies translation assignments in the supplied nonnil transaction.
func SetIn[M any, K comparable](ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], assignments ...Assignment[M, K]) error {
	if tx == nil {
		return invalid()
	}
	return set(ctx, tx, m, owner, assignments)
}
func set[M any, K comparable](ctx context.Context, outer *database.Tx, m *Manager, reference model.Reference[M, K], input []Assignment[M, K]) error {
	assignments, err := prepareAssignments(m, input)
	if err != nil {
		return err
	}
	return m.write(ctx, outer, func(ctx context.Context, tx *database.Tx) error {
		return upsert(ctx, tx, m, reference, assignments)
	})
}

// write runs fn in the manager's own transaction, or joins outer through the
// store's savepoint and schema scope.
func (m *Manager) write(ctx context.Context, outer *database.Tx, fn func(context.Context, *database.Tx) error) error {
	if outer != nil {
		return m.store.Join(ctx, outer, fn)
	}
	return m.store.Write(ctx, fn)
}

// prepareAssignments validates declarations, locale syntax and text bounds
// before any transaction starts.
func prepareAssignments[M any, K comparable](m *Manager, input []Assignment[M, K]) ([]Assignment[M, K], error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if len(input) == 0 || len(input) > MaxAssignments {
		return nil, invalid()
	}
	assignments := slices.Clone(input)
	for _, a := range assignments {
		if err := a.field.check(m); err != nil {
			return nil, err
		}
		if a.locale.Validate() != nil || !validText(a.text, a.field.definition.options.MaxBytes) {
			return nil, invalid()
		}
	}
	return assignments, nil
}

// upsert locks the owner and writes prepared assignments with one set-based
// INSERT ... ON CONFLICT, rejecting unsupported locales and duplicates.
func upsert[M any, K comparable](ctx context.Context, tx *database.Tx, m *Manager, reference model.Reference[M, K], assignments []Assignment[M, K]) error {
	locales, err := i18n.SnapshotLocales(ctx, m.catalog)
	if err != nil {
		return err
	}
	return upsertWithLocales(ctx, tx, m, reference, assignments, locales)
}

func upsertWithLocales[M any, K comparable](ctx context.Context, tx *database.Tx, m *Manager, reference model.Reference[M, K], assignments []Assignment[M, K], locales i18n.LocaleSet) error {
	owner := assignments[0].field.definition.owner
	subject, err := owner.Subject(reference)
	if err != nil {
		return err
	}
	keys := make([]string, len(assignments))
	seen := make(map[string]bool, len(assignments))
	for i, a := range assignments {
		if a.field.definition.owner.Scope() != owner.Scope() || !locales.Contains(a.locale) {
			return invalid()
		}
		keys[i] = extensions.Digest(subject.Scope, subject.Key, string(a.field.Name()), string(a.locale))
		if seen[keys[i]] {
			return safeerror.NewFault(fault.Duplicate, "duplicate translated field and locale")
		}
		seen[keys[i]] = true
	}
	if _, err := owner.Lock(ctx, tx, m.store.Registry(), reference); err != nil {
		return err
	}
	q, f := store.Translations.Query(), store.Translations
	existing, err := rows.Read(store.TranslationsIndex(q.Where(orm.In(f.KeyColumn, keys...)))).All(ctx, tx)
	if err != nil {
		return err
	}
	rows := extensionrow.ForSubject(owner, subject)
	for _, row := range existing {
		if err := validateOwnerIndex(rows, row); err != nil {
			return err
		}
	}
	count, err := orm.Count(ctx, tx, q.Where(orm.Eq(f.Scope, subject.Scope), orm.Eq(f.SubjectKey, subject.Key)))
	if err != nil {
		return err
	}
	if count+int64(len(assignments)-len(existing)) > MaxRowsPerOwner {
		return safeerror.NewFault(fault.Conflict, "model translation row limit reached")
	}
	now, err := m.store.Now()
	if err != nil {
		return err
	}
	// One set-based INSERT ... ON CONFLICT for every assignment
	// (MaxAssignments is below orm.MaxInsertRows).
	drafts := make([][]orm.Assignment[store.Translation], len(assignments))
	for i, a := range assignments {
		drafts[i] = []orm.Assignment[store.Translation]{orm.Set(store.Translations.KeyColumn, keys[i]), orm.Set(store.Translations.Owner, string(owner.Name())), orm.Set(store.Translations.Scope, subject.Scope), orm.Set(store.Translations.SubjectKey, subject.Key), orm.Set(store.Translations.Identity, subject.Identity), orm.Set(store.Translations.Field, string(a.field.Name())), orm.Set(store.Translations.Locale, string(a.locale)), orm.Set(store.Translations.Value, a.text), orm.Set(store.Translations.CreatedAt, now), orm.Set(store.Translations.UpdatedAt, now)}
	}
	_, err = orm.UpsertMany(ctx, tx, q, orm.OnConflict(orm.ConflictKey(f.KeyColumn)).DoUpdate(orm.ConflictIncoming(f.Value), orm.ConflictIncoming(f.UpdatedAt)), drafts)
	return err
}

// Forget removes this field's translation for a locale and reports whether it
// was removed. With an error, it returns true only when the error confirms the
// commit.
func (f Field[M, K]) Forget(ctx context.Context, m *Manager, owner model.Reference[M, K], locale i18n.LocaleID) (bool, error) {
	if err := f.check(m); err != nil {
		return false, err
	}
	removed := false
	err := m.store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		removed = false
		var err error
		removed, err = f.forget(ctx, tx, m, owner, locale)
		return err
	})
	return removed && sqloutcome.ConfirmedOuterCommit(err), err
}

// forget removes one supported locale's text after locking the owner in tx.
func (f Field[M, K]) forget(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K], locale i18n.LocaleID) (bool, error) {
	locales, err := i18n.SnapshotLocales(ctx, m.catalog)
	if err != nil {
		return false, err
	}
	if !locales.Contains(locale) {
		return false, invalid()
	}
	subject, err := f.definition.owner.Lock(ctx, tx, m.store.Registry(), owner)
	if err != nil {
		return false, err
	}
	q, fields := store.Translations.Query(), store.Translations
	rows, err := orm.DeleteEach(ctx, tx, q.Where(orm.Eq(fields.KeyColumn, extensions.Digest(subject.Scope, subject.Key, string(f.Name()), string(locale)))), 1)
	return len(rows) == 1, err
}
