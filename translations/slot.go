package translations

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"maps"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/blanktext"
	"github.com/weiloon1234/Foundry-Go/internal/extensionslot"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Text is a model slot holding one translated field's values. The zero value
// is not loaded. Reading a slot performs no I/O; its values are an immutable
// snapshot taken with one supported/default locale catalog snapshot.
type Text struct {
	values Values
	loaded bool
}

// IsLoaded reports whether the slot was filled by a loader.
func (t Text) IsLoaded() bool { return t.loaded }

// Values returns the loaded snapshot and whether the slot was loaded.
func (t Text) Values() (Values, bool) { return t.values, t.loaded }

// Exact returns the text stored for exactly this supported locale. Empty text
// is a present value.
func (t Text) Exact(locale i18n.LocaleID) (value.Optional[string], error) {
	if !t.loaded {
		return value.Optional[string]{}, notLoaded()
	}
	return t.values.Exact(locale)
}

// Resolve follows the requested locale, its supported regional parents, the
// catalog default and then the remaining supported locales.
func (t Text) Resolve(locale i18n.LocaleID) (value.Optional[Resolved], error) {
	if !t.loaded {
		return value.Optional[Resolved]{}, notLoaded()
	}
	return t.values.Resolve(locale)
}

// ResolveRequest resolves the request's locale, i18n.RequestLocale, or the
// catalog default when the context carries none.
func (t Text) ResolveRequest(ctx context.Context) (value.Optional[Resolved], error) {
	if !t.loaded {
		return value.Optional[Resolved]{}, notLoaded()
	}
	locale, ok := i18n.RequestLocale(ctx)
	if !ok {
		locale = t.values.locales.Default()
	}
	return t.values.Resolve(locale)
}

// Format writes a fixed label without exposing translated slot data.
func (Text) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("translated text slot")) }

// MarshalJSON rejects direct JSON serialization of a translated text slot.
func (Text) MarshalJSON() ([]byte, error) { return nil, invalid() }

func notLoaded() error {
	return safeerror.NewFault(fault.Missing, "translated slot is not loaded; load it with With or Load")
}

// textSlot binds one model's Text field to its translated-field declaration.
// TextOf wraps it in a TextHandle, usually held in the application's
// <Model>Extensions variable; applications bind a manager once with From. A
// bound handle's Relation is an eager-loading relation for With and Load.
type textSlot[M any, K comparable] struct {
	loader  extensionslot.Slot[M]
	field   Field[M, K]
	binding extensions.SlotBinding[M, K, Text]
	manager *Manager
}

// defineText builds the slot behind TextOf. It reuses Define, so the slot and
// the explicit Field API share one registration.
func defineText[M any, K comparable](owner extensions.Owner[M, K], name Name, options Options, binding extensions.SlotBinding[M, K, Text]) textSlot[M, K] {
	s := textSlot[M, K]{field: Define(owner, name, options), binding: binding}
	s.loader = s.relation(nil)
	return s
}

// name is the stored field name.
func (s textSlot[M, K]) name() Name { return s.field.Name() }

// options returns the declared text bounds and input requirement.
func (s textSlot[M, K]) options() Options {
	if s.field.definition == nil {
		return Options{}
	}
	return s.field.definition.options
}

// describe returns the slot's inspection snapshot.
func (s textSlot[M, K]) describe() extensions.SlotDescription {
	options := s.options()
	require := map[i18n.LocaleRequirement]string{i18n.DefaultLocale: "default", i18n.AllLocales: "all"}[options.Require]
	return extensions.SlotDescription{Field: s.binding.Field, Kind: "text", Name: string(s.name()), Storage: "foundry_model_translations", MaxBytes: int64(options.MaxBytes), Require: require}
}

// from returns a copy that borrows the manager. A nil manager leaves the slot
// unbound; loading and writes then report fault.Missing.
func (s textSlot[M, K]) from(m *Manager) textSlot[M, K] {
	s.manager = m
	if m == nil {
		s.loader = s.relation(nil)
		return s
	}
	s.loader = s.relation(s.fetch)
	return s
}

// validate checks the declaration and generated binding.
func (s textSlot[M, K]) validate() error {
	if err := s.binding.Validate(); err != nil {
		return err
	}
	return s.field.Validate()
}

// registration is the manager registration of the underlying field, including
// the slot binding's validation.
func (s textSlot[M, K]) registration() Registration {
	registration := s.field.Registration()
	if err := s.binding.Validate(); err != nil && registration.validate != nil {
		registration.validate = func(*extensions.Registry) error { return err }
	}
	return registration
}

// bound returns the manager, or a Missing fault naming an unbound slot.
func (s textSlot[M, K]) bound() (*Manager, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if s.manager == nil {
		return nil, s.unbound()
	}
	return s.manager, nil
}
func (s textSlot[M, K]) unbound() error {
	return safeerror.NewFault(fault.Missing, "translated slot "+s.binding.Field+" is not bound to a translations manager; bind it with <Model>Extensions.From(runtime)")
}

func (s textSlot[M, K]) relation(fetch extensionslot.Fetch[M, Text]) extensionslot.Slot[M] {
	table := ""
	if s.field.definition != nil {
		table = extensions.ORMIdentity(s.field.definition.owner).ModelName()
	}
	return extensionslot.New(extensionslot.Binding[M, Text]{
		Name: s.binding.Field, Table: table, Get: s.binding.Get, Set: s.binding.Set,
		Loaded:  Text.IsLoaded,
		Count:   func(t Text) int { return boolCount(t.loaded) },
		Fetch:   fetch,
		Unbound: s.unbound(),
	})
}

// fetch loads one relation batch of parents, halving it when it exceeds the
// row or byte limit. Owners that are soft-deleted or do not exist keep an
// unloaded slot.
func (s textSlot[M, K]) fetch(ctx context.Context, executor database.Executor, parents []M) ([]Text, error) {
	m, err := s.bound()
	if err != nil {
		return nil, err
	}
	if err := s.field.check(m); err != nil {
		return nil, err
	}
	var locales i18n.LocaleSet
	return extensions.LoadInParts(ctx, parents, len(parents), errBatchLimit, func(ctx context.Context, part []M) ([]Text, error) {
		references := make([]model.Reference[M, K], len(part))
		for i, parent := range part {
			references[i] = s.binding.Reference(parent)
		}
		var batch Batch[M, K]
		if err := m.store.ReadFor(ctx, executor, func(ctx context.Context, tx *database.Tx) error {
			var err error
			// Capture under the store's read admission and reuse on split retries.
			if locales.Default() == "" {
				locales, err = i18n.SnapshotLocales(ctx, m.catalog)
				if err != nil {
					return err
				}
			}
			batch, err = s.field.loadIn(ctx, tx, m, references, locales)
			return err
		}); err != nil {
			return nil, err
		}
		result := make([]Text, len(part))
		for i := range references {
			values, err := batch.getAt(i)
			if callback.ErrorIs(err, database.NotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			result[i] = Text{values: values, loaded: true}
		}
		return result, nil
	})
}

// saveIn merges input into the stored text of owner inside tx: supplied
// locales are upserted in one statement and others stay unchanged. Every
// entry is validated before writing; empty text is a present value. A parent
// rollback rolls the write back. Empty input writes nothing.
func (s textSlot[M, K]) saveIn(ctx context.Context, tx *database.Tx, owner M, input map[i18n.LocaleID]string) error {
	if tx == nil {
		return invalid()
	}
	return s.saveWithTx(ctx, tx, owner, input)
}

// save is SaveIn in the manager's own transaction.
func (s textSlot[M, K]) save(ctx context.Context, owner M, input map[i18n.LocaleID]string) error {
	return s.saveWithTx(ctx, nil, owner, input)
}

// syncIn makes the supported locales of this field exactly input inside tx:
// supplied locales are upserted and every other supported locale is removed.
// Run SyncIn at READ COMMITTED. Options.Require requires nonblank text for
// required locales. Locales removed from the catalog keep their retained rows.
func (s textSlot[M, K]) syncIn(ctx context.Context, tx *database.Tx, owner M, input map[i18n.LocaleID]string) error {
	if tx == nil {
		return invalid()
	}
	return s.syncWithTx(ctx, tx, owner, input)
}

// sync is SyncIn in the manager's own transaction.
func (s textSlot[M, K]) sync(ctx context.Context, owner M, input map[i18n.LocaleID]string) error {
	return s.syncWithTx(ctx, nil, owner, input)
}

// forgetIn removes one supported locale's text inside tx and reports whether
// a row existed. With an error it returns false.
func (s textSlot[M, K]) forgetIn(ctx context.Context, tx *database.Tx, owner M, locale i18n.LocaleID) (bool, error) {
	if tx == nil {
		return false, invalid()
	}
	m, err := s.bound()
	if err != nil {
		return false, err
	}
	if err := s.field.check(m); err != nil {
		return false, err
	}
	removed := false
	err = m.write(ctx, tx, func(ctx context.Context, tx *database.Tx) error {
		removed = false
		var err error
		removed, err = s.field.forget(ctx, tx, m, s.binding.Reference(owner), locale)
		return err
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// forget is ForgetIn in the manager's own transaction.
func (s textSlot[M, K]) forget(ctx context.Context, owner M, locale i18n.LocaleID) (bool, error) {
	m, err := s.bound()
	if err != nil {
		return false, err
	}
	return s.field.Forget(ctx, m, s.binding.Reference(owner), locale)
}

// clearIn removes every locale of this field inside tx and returns the count.
// With an error it returns 0.
func (s textSlot[M, K]) clearIn(ctx context.Context, tx *database.Tx, owner M) (int, error) {
	if tx == nil {
		return 0, invalid()
	}
	m, err := s.bound()
	if err != nil {
		return 0, err
	}
	if err := s.field.check(m); err != nil {
		return 0, err
	}
	count := 0
	err = m.write(ctx, tx, func(ctx context.Context, tx *database.Tx) error {
		count = 0
		var err error
		count, err = s.field.clear(ctx, tx, m, s.binding.Reference(owner))
		return err
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// clear is ClearIn in the manager's own transaction.
func (s textSlot[M, K]) clear(ctx context.Context, owner M) (int, error) {
	m, err := s.bound()
	if err != nil {
		return 0, err
	}
	return s.field.Clear(ctx, m, s.binding.Reference(owner))
}

// rule validates complete translated input, written with SyncIn, with one
// catalog snapshot per check: keys must be supported locales, Options.Require
// locales need nonblank text and each text is bounded by MaxBytes. Attach it
// to the request field, for example validation.Rules(fields.Title, x.Title.Rule()). An
// unbound slot yields a rule that fails endpoint registration.
func (s textSlot[M, K]) rule() validation.Rule[map[i18n.LocaleID]string] {
	return s.ruleFor(s.options().Require)
}

// mergeRule validates partial translated input, written with SaveIn: keys must
// be supported locales and each text is bounded by MaxBytes. Options.Require
// does not apply, because a merge keeps the locales it does not mention.
func (s textSlot[M, K]) mergeRule() validation.Rule[map[i18n.LocaleID]string] {
	return s.ruleFor(i18n.OptionalLocales)
}

func (s textSlot[M, K]) ruleFor(require i18n.LocaleRequirement) validation.Rule[map[i18n.LocaleID]string] {
	var catalog i18n.LocaleCatalog
	if s.manager != nil {
		catalog = s.manager.catalog
	}
	// The value rules mirror the write's text validation: no NUL characters and
	// the byte bound (JSON decoding already guarantees valid UTF-8). MaxBytes
	// refuses NUL too, so the first rule alone names it.
	return validation.All(
		validation.Locales[map[i18n.LocaleID]string](catalog, require),
		validation.EachValue[map[i18n.LocaleID]string](validation.Bail(validation.NotMatches[string]("\\x00"), validation.MaxBytes[string](s.options().MaxBytes))),
	)
}

func (s textSlot[M, K]) saveWithTx(ctx context.Context, outer *database.Tx, owner M, input map[i18n.LocaleID]string) error {
	m, err := s.bound()
	if err != nil {
		return err
	}
	if len(input) == 0 {
		return nil
	}
	assignments, err := prepareAssignments(m, s.assignments(input))
	if err != nil {
		return err
	}
	return m.write(ctx, outer, func(ctx context.Context, tx *database.Tx) error {
		return upsert(ctx, tx, m, s.binding.Reference(owner), assignments)
	})
}

func (s textSlot[M, K]) syncWithTx(ctx context.Context, outer *database.Tx, owner M, input map[i18n.LocaleID]string) error {
	m, err := s.bound()
	if err != nil {
		return err
	}
	if err := s.field.check(m); err != nil {
		return err
	}
	var assignments []Assignment[M, K]
	if len(input) > 0 {
		if assignments, err = prepareAssignments(m, s.assignments(input)); err != nil {
			return err
		}
	}
	reference := s.binding.Reference(owner)
	return m.write(ctx, outer, func(ctx context.Context, tx *database.Tx) error {
		if outer != nil {
			if err := store.RequireReadCommitted(ctx, tx, "synchronize translations in a READ COMMITTED transaction"); err != nil {
				return err
			}
		}
		locales, err := i18n.SnapshotLocales(ctx, m.catalog)
		if err != nil {
			return err
		}
		for _, locale := range s.options().Require.Required(locales) {
			if blanktext.Is(input[locale]) {
				return safeerror.NewFault(fault.Invalid, "translated slot "+s.binding.Field+" requires text for locale "+string(locale))
			}
		}
		if len(assignments) > 0 {
			if err := upsertWithLocales(ctx, tx, m, reference, assignments, locales); err != nil {
				return err
			}
		} else if _, err := s.field.definition.owner.Lock(ctx, tx, m.store.Registry(), reference); err != nil {
			return err
		}
		var removed []string
		for _, locale := range locales.Locales() {
			if _, kept := input[locale]; !kept {
				removed = append(removed, string(locale))
			}
		}
		if len(removed) == 0 {
			return nil
		}
		owner := s.field.definition.owner
		subject, err := owner.SubjectKey(reference)
		if err != nil {
			return err
		}
		fields := store.Translations
		_, err = deleteRows(ctx, tx, store.Translations.Query().Where(orm.Eq(fields.Scope, owner.Scope()), orm.Eq(fields.SubjectKey, subject), orm.Eq(fields.Field, string(s.field.Name())), orm.In(fields.Locale, removed...)))
		return err
	})
}

// assignments orders input by locale, so validation and writes are
// deterministic for Go's randomized map iteration.
func (s textSlot[M, K]) assignments(input map[i18n.LocaleID]string) []Assignment[M, K] {
	locales := slices.Sorted(maps.Keys(input))
	result := make([]Assignment[M, K], len(locales))
	for i, locale := range locales {
		result[i] = s.field.SetValue(locale, input[locale])
	}
	return result
}

func boolCount(loaded bool) int {
	if loaded {
		return 1
	}
	return 0
}

// Format writes a fixed label without exposing the slot descriptor.
func (textSlot[M, K]) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte("translated text slot descriptor"))
}
