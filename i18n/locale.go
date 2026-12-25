// Package i18n owns shared locale identities, immutable UI catalogs, request
// locale resolution and bounded plain-text formatting. Model content uses the
// same locale snapshots with its own separate fallback policy.
package i18n

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/localetag"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"golang.org/x/text/language"
)

// LocaleID identifies a canonical locale.
type LocaleID string

// MaxLocales is the most supported locales a LocaleSet holds; NewLocaleSet
// refuses a longer list.
const MaxLocales = 64

// ParseLocale normalizes a BCP 47 tag. It does not grant membership in a
// supported-locale catalog. Operations require both validity and membership.
func ParseLocale(text string) (LocaleID, error) {
	if len(text) == 0 || len(text) > 128 {
		return "", invalidLocale()
	}
	tag, err := language.Parse(text)
	if err != nil {
		return "", invalidLocale()
	}
	return LocaleID(tag.String()), nil
}

// Validate checks that the locale identifier is valid and canonical.
func (id LocaleID) Validate() error {
	canonical, err := ParseLocale(string(id))
	if err != nil || canonical != id {
		return invalidLocale()
	}
	return nil
}

// LocaleSet is an immutable snapshot. Its zero value is invalid. It also
// implements LocaleCatalog for applications with a static configured set.
type LocaleSet struct {
	ids           []LocaleID
	defaultLocale LocaleID
}

// NewLocaleSet copies, sorts, and validates a nonempty locale list containing the default,
// rejecting duplicates.
func NewLocaleSet(defaultLocale LocaleID, locales ...LocaleID) (LocaleSet, error) {
	if len(locales) == 0 || len(locales) > MaxLocales || defaultLocale.Validate() != nil {
		return LocaleSet{}, invalidLocale()
	}
	ids := slices.Clone(locales)
	slices.Sort(ids)
	for i, id := range ids {
		if id.Validate() != nil || i > 0 && ids[i-1] == id {
			return LocaleSet{}, invalidLocale()
		}
	}
	if _, ok := slices.BinarySearch(ids, defaultLocale); !ok {
		return LocaleSet{}, invalidLocale()
	}
	return LocaleSet{ids: ids, defaultLocale: defaultLocale}, nil
}

// Validate checks the locale count and default membership.
func (s LocaleSet) Validate() error {
	if len(s.ids) == 0 || len(s.ids) > MaxLocales {
		return invalidLocale()
	}
	if _, ok := slices.BinarySearch(s.ids, s.defaultLocale); !ok {
		return invalidLocale()
	}
	return nil
}

// Default returns the set's default locale.
func (s LocaleSet) Default() LocaleID { return s.defaultLocale }

// Locales returns a copy of the sorted locale identifiers.
func (s LocaleSet) Locales() []LocaleID { return slices.Clone(s.ids) }

// Contains reports whether the locale is in the set.
func (s LocaleSet) Contains(id LocaleID) bool { _, ok := slices.BinarySearch(s.ids, id); return ok }

// Match returns id when it is supported, otherwise its nearest supported relative:
// a parent tag (en-GB → en, zh-Hant-TW → zh-Hant), then the language with the
// script that id implies (zh-CN → zh-Hans, zh-TW → zh-Hant), then the bare
// language. A tag that names a script never selects a bare language written in
// another one: zh-Hans → zh, but zh-Hant selects nothing among en and zh.
// Unrelated siblings are never selected. This is the single parent-locale rule
// shared by request resolution, UI catalog lookup, model-content fallback and the
// generated client's matchLocale.
func (s LocaleSet) Match(id LocaleID) (LocaleID, bool) {
	if s.Contains(id) {
		return id, true
	}
	for relative := range localetag.Relatives(string(id)) {
		if s.Contains(LocaleID(relative)) {
			return LocaleID(relative), true
		}
	}
	return "", false
}

// appendChain appends requested, its supported relatives, then final, skipping
// duplicates. Chains are short (bounded by subtags), so a linear scan is used.
func (s LocaleSet) appendChain(result []LocaleID, requested, final LocaleID) []LocaleID {
	result = append(result, requested)
	for relative := range localetag.Relatives(string(requested)) {
		if id := LocaleID(relative); s.Contains(id) && !slices.Contains(result, id) {
			result = append(result, id)
		}
	}
	if !slices.Contains(result, final) {
		result = append(result, final)
	}
	return result
}

// Fallbacks returns requested, its supported relatives in the order of Match, the
// default, then remaining supported locales in lexical order, without
// duplicates. Unsupported requested IDs fail.
func (s LocaleSet) Fallbacks(requested LocaleID) ([]LocaleID, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if !s.Contains(requested) {
		return nil, invalidLocale()
	}
	result := s.appendChain(make([]LocaleID, 0, len(s.ids)), requested, s.defaultLocale)
	for _, id := range s.ids {
		if !slices.Contains(result, id) {
			result = append(result, id)
		}
	}
	return result, nil
}

// Snapshot returns this validated locale set after checking the context.
func (s LocaleSet) Snapshot(ctx context.Context) (LocaleSet, error) {
	if ctx == nil {
		return LocaleSet{}, invalidLocale()
	}
	if err := ctx.Err(); err != nil {
		return LocaleSet{}, err
	}
	if err := s.Validate(); err != nil {
		return LocaleSet{}, err
	}
	return s, nil
}

// LocaleCatalog returns one consistent supported/default snapshot per operation.
// Implementations are borrowed, concurrent-safe and context-aware. Snapshot must
// not resolve a process-global or goroutine-global request locale.
type LocaleCatalog interface {
	// Snapshot returns the current locale set for the supplied context.
	Snapshot(context.Context) (LocaleSet, error)
}

// ValidateLocaleCatalog rejects nil locale catalogs, including typed nil values.
func ValidateLocaleCatalog(c LocaleCatalog) error {
	if nilvalue.Is(c) {
		return invalidLocale()
	}
	return nil
}

// SnapshotLocales isolates extension panics/Goexit and waits for actual return.
// Managers call it inside their own bounded operation lifetime. The framework's
// immutable LocaleSet and *Catalog run no application code, so they are read
// directly without an isolation goroutine.
func SnapshotLocales(ctx context.Context, c LocaleCatalog) (LocaleSet, error) {
	if ctx == nil {
		return LocaleSet{}, invalidLocale()
	}
	if err := ctx.Err(); err != nil {
		return LocaleSet{}, err
	}
	if err := ValidateLocaleCatalog(c); err != nil {
		return LocaleSet{}, err
	}
	switch framework := c.(type) {
	case LocaleSet:
		return framework.Snapshot(ctx)
	case *Catalog:
		return framework.Snapshot(ctx)
	}
	var result LocaleSet
	err := callback.Isolated("locale catalog", func() error {
		var err error
		result, err = c.Snapshot(ctx)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return result.Validate()
	})
	if err != nil {
		return LocaleSet{}, err
	}
	return result, nil
}
func invalidLocale() error {
	return safeerror.NewFault(fault.Invalid, "invalid locale or locale catalog")
}
