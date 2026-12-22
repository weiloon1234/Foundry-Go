// Package settings persists values through registered, typed key declarations.
// Form presentation is separate from the value codec and grants no access rights.
package settings

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/extensionvalue"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Name identifies a setting declaration.
type Name string

// Version identifies a persisted setting schema version.
type Version uint32

// Group identifies a settings presentation group.
type Group string

// Kind identifies a setting's presentation kind.
type Kind string

const (
	// Text selects a single-line text input. An empty Presentation.Kind becomes Text.
	Text Kind = "text"
	// Textarea selects a multi-line text input.
	Textarea Kind = "textarea"
	// Number selects a numeric input.
	Number Kind = "number"
	// Boolean selects an on/off control.
	Boolean Kind = "boolean"
	// Select picks one choice. The application supplies the choices, for example in Presentation.Parameters.
	Select Kind = "select"
	// Multiselect picks several choices, which the application supplies, so the key's value is normally a list.
	Multiselect Kind = "multiselect"
	// Email selects an email address input. Only the key's codec validates the address.
	Email Kind = "email"
	// URL selects a web address input. Only the key's codec validates the address.
	URL Kind = "url"
	// Color selects a color picker.
	Color Kind = "color"
	// Date selects a calendar date picker.
	Date Kind = "date"
	// Datetime selects a date and time picker.
	Datetime Kind = "datetime"
	// File selects a file picker. Settings store only what the codec encodes, never the uploaded file.
	File Kind = "file"
	// Image selects a picture picker. Settings store only what the codec encodes, never the uploaded image.
	Image Kind = "image"
	// JSON selects an editor for structured data.
	JSON Kind = "json"
	// Password selects a masked input. The value is still stored and returned in clear text.
	Password Kind = "password"
	// Code selects a source code editor.
	Code Kind = "code"
	// MaxKeys is the most registrations New accepts and the largest ListPage limit.
	MaxKeys = 1000
	// MaxValueBytes is the largest encoded JSON of one setting's value; writing or reading a larger one fails.
	MaxValueBytes = extensionvalue.MaxBytes
	// MaxBatchBytes is the most JSON (values and presentation parameters) one ListPage page holds; the page ends
	// early and Page.Next continues.
	MaxBatchBytes = extensionvalue.MaxBatchBytes
)

// Validate checks that the setting presentation kind is supported.
func (k Kind) Validate() error {
	switch k {
	case Text, Textarea, Number, Boolean, Select, Multiselect, Email, URL, Color, Date, Datetime, File, Image, JSON, Password, Code:
		return nil
	}
	return invalid()
}

// Presentation describes an administrative form. Password is only a masked
// widget; settings storage does not encrypt values. Parameters are explicitly
// dynamic JSON object data for the application's chosen widget.
type Presentation struct {
	// Kind is the form widget, Text when empty. An unsupported kind is refused. The stored value is not checked
	// against it; the key's codec does that.
	Kind Kind
	// Group is the group the setting is listed under, "general" when empty. It must be a semantic identifier, and Filter.Group selects by it.
	Group Group
	// Label is the form label, optional, at most 512 bytes of valid UTF-8 without NUL characters.
	Label string
	// Description is optional help text for the form, at most 8192 bytes of valid UTF-8 without NUL characters.
	Description string
	// Order sorts settings inside their group, lowest first; equal numbers sort by name.
	Order int32
	// Public makes the setting match Filter.PublicOnly. It grants no access by itself: the application decides
	// who may read it.
	Public bool
	// Parameters is a JSON object for the widget, such as its choices; zero becomes {}. At most 16 KiB, and
	// anything but an object is refused. The framework does not interpret it.
	Parameters value.JSON[json.RawMessage]
}

func (p Presentation) normalized() (Presentation, error) {
	if p.Kind == "" {
		p.Kind = Text
	}
	if p.Group == "" {
		p.Group = "general"
	}
	if p.Parameters.IsZero() {
		var err error
		p.Parameters, err = value.ParseJSON[json.RawMessage](`{}`)
		if err != nil {
			return Presentation{}, err
		}
	}
	return p, p.Validate()
}

// Validate validates the presentation kind, group, bounded text, and JSON object parameters.
func (p Presentation) Validate() error {
	if err := p.Kind.Validate(); err != nil {
		return err
	}
	if !identifier.Semantic(string(p.Group)) || !validText(p.Label, 512) || !validText(p.Description, 8192) {
		return invalid()
	}
	raw, err := p.Parameters.Text()
	if err != nil {
		return err
	}
	if len(raw) > 16384 || len(raw) == 0 || raw[0] != '{' {
		return invalid()
	}
	return nil
}
func validText(s string, max int) bool {
	if len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == 0 {
			return false
		}
	}
	return true
}

type declarationID struct{ nonzero byte }

// Key is a typed, versioned setting declaration.
type Key[V any] struct{ definition *definition[V] }
type definition[V any] struct {
	name         Name
	version      Version
	codec        contract.JSON[V]
	presentation Presentation
	id           *declarationID
	err          error
}

// Define creates a typed setting key, retaining presentation normalization errors for validation.
func Define[V any](name Name, version Version, codec contract.JSON[V], presentation Presentation) Key[V] {
	p, err := presentation.normalized()
	return Key[V]{&definition[V]{name: name, version: version, codec: codec, presentation: p, id: &declarationID{}, err: err}}
}

// Name returns the setting name, or an empty name for an undefined key.
func (k Key[V]) Name() Name {
	if k.definition == nil {
		return ""
	}
	return k.definition.name
}

// Version returns the setting version, or zero for an undefined key.
func (k Key[V]) Version() Version {
	if k.definition == nil {
		return 0
	}
	return k.definition.version
}

// Validate checks the definition, name, version, presentation, and value codec.
func (k Key[V]) Validate() error {
	if k.definition == nil || k.definition.err != nil || !identifier.Semantic(string(k.Name())) || k.Version() == 0 {
		return invalid()
	}
	if err := k.definition.presentation.Validate(); err != nil {
		return err
	}
	return k.definition.codec.Validate()
}

// Format writes a fixed label without exposing the setting key.
func (Key[V]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("typed setting key")) }

// Registration holds a setting's registry identity, presentation, codec validation, and upgrade
// callbacks.
type Registration struct {
	name         Name
	version      Version
	id           *declarationID
	presentation Presentation
	cache        time.Duration
	validate     func() error
	decode       func(context.Context, value.JSON[json.RawMessage]) error
	upgrades     map[Version]func(context.Context, value.JSON[json.RawMessage]) (value.JSON[json.RawMessage], error)
}

// MaxCacheTTL bounds how long a process may serve a cached setting. It is also
// the upper bound on staleness after a write made by another process.
const MaxCacheTTL = time.Hour

// Upgrade converts a value persisted by an earlier declaration version. It is
// declared next to the key and applied by reads and by Reconcile.
type Upgrade[V any] struct {
	from     Version
	validate func() error
	convert  func(context.Context, value.JSON[json.RawMessage]) (V, error)
}

// UpgradeFrom decodes a stored value of an earlier version with that version's
// codec, then converts it. The result is re-encoded and validated by the current
// codec. convert is application code: it must be deterministic and must not
// perform I/O; panics are contained and reported as failures.
func UpgradeFrom[Old, V any](from Version, previous contract.JSON[Old], convert func(context.Context, Old) (V, error)) Upgrade[V] {
	return Upgrade[V]{from: from, validate: func() error {
		if from == 0 || convert == nil {
			return invalid()
		}
		return previous.Validate()
	}, convert: func(ctx context.Context, stored value.JSON[json.RawMessage]) (V, error) {
		old, err := extensionvalue.Decode(ctx, previous, stored)
		if err != nil {
			return *new(V), err
		}
		var result V
		err = callback.Invoke("upgrade stored setting", func() error {
			var err error
			result, err = convert(ctx, old)
			return err
		})
		return result, err
	}}
}

// Options adds optional registration behavior. The zero value is Registration().
//
// Cache enables the manager's per-process read cache for this key: Get, GetOr,
// Find, Load and LoadGroup serve a validated snapshot for at most Cache, then
// read again. Writes through the same manager invalidate the entry immediately
// and again after commit. Other processes observe a write after at most Cache.
// Zero disables caching; the maximum is MaxCacheTTL.
//
// Upgrades declare conversions for values stored by earlier versions.
type Options[V any] struct {
	// Cache is how long this manager may answer reads of the key from memory. A negative duration or one above
	// MaxCacheTTL makes New fail.
	Cache time.Duration
	// Upgrades holds at most one conversion per stored version, each from a version below the key's own; New
	// refuses anything else.
	Upgrades []Upgrade[V]
}

// Registration returns a registration with default options.
func (k Key[V]) Registration() Registration { return k.RegistrationWith(Options[V]{}) }

// RegistrationWith returns a registration with cache and upgrade options, copying the upgrade
// slice.
func (k Key[V]) RegistrationWith(options Options[V]) Registration {
	if k.definition == nil {
		return Registration{}
	}
	upgrades := slices.Clone(options.Upgrades)
	r := Registration{name: k.Name(), version: k.Version(), id: k.definition.id, presentation: k.definition.presentation, cache: options.Cache, decode: func(ctx context.Context, v value.JSON[json.RawMessage]) error {
		_, err := extensionvalue.Decode(ctx, k.definition.codec, v)
		return err
	}}
	r.validate = func() error {
		if err := k.Validate(); err != nil {
			return err
		}
		if options.Cache < 0 || options.Cache > MaxCacheTTL {
			return invalid()
		}
		seen := make(map[Version]bool, len(upgrades))
		for _, upgrade := range upgrades {
			if upgrade.validate == nil || upgrade.convert == nil || seen[upgrade.from] || upgrade.from >= k.Version() {
				return invalid()
			}
			if err := upgrade.validate(); err != nil {
				return err
			}
			seen[upgrade.from] = true
		}
		return nil
	}
	if len(upgrades) > 0 {
		r.upgrades = make(map[Version]func(context.Context, value.JSON[json.RawMessage]) (value.JSON[json.RawMessage], error), len(upgrades))
		for _, upgrade := range upgrades {
			r.upgrades[upgrade.from] = func(ctx context.Context, stored value.JSON[json.RawMessage]) (value.JSON[json.RawMessage], error) {
				converted, err := upgrade.convert(ctx, stored)
				if err != nil {
					return value.JSON[json.RawMessage]{}, err
				}
				return extensionvalue.Encode(ctx, k.definition.codec, converted)
			}
		}
	}
	return r
}

// Selection names one registered key for a batched read. Key implements it;
// the declaration identity, not a lookalike name, selects the stored row.
type Selection interface {
	selection() (Name, *declarationID)
}

func (k Key[V]) selection() (Name, *declarationID) {
	if k.definition == nil {
		return "", nil
	}
	return k.definition.name, k.definition.id
}

// Manager borrows the extension Store, which owns admission and shutdown. Its
// optional read cache is owned by this manager instance only.
type Manager struct {
	store *extensions.Store
	keys  map[Name]Registration
	cache *cache
}

// New validates and registers setting keys against an extension store, rejecting duplicate names.
func New(store *extensions.Store, keys ...Registration) (*Manager, error) {
	if err := store.Validate(); err != nil {
		return nil, err
	}
	if len(keys) > MaxKeys {
		return nil, invalid()
	}
	m := &Manager{store: store, keys: make(map[Name]Registration, len(keys))}
	for _, key := range keys {
		if key.id == nil || key.validate == nil || key.decode == nil {
			return nil, invalid()
		}
		if err := key.validate(); err != nil {
			return nil, err
		}
		if _, ok := m.keys[key.name]; ok {
			return nil, safeerror.NewFault(fault.Duplicate, "setting already registered")
		}
		m.keys[key.name] = key
		if key.cache > 0 && m.cache == nil {
			m.cache = newCache(store.Clock())
		}
	}
	return m, nil
}

// Validate checks that the manager and its extension store are initialized.
func (m *Manager) Validate() error {
	if m == nil || m.keys == nil {
		return invalid()
	}
	return m.store.Validate()
}
func (k Key[V]) check(m *Manager) error {
	if err := k.Validate(); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if m.keys[k.Name()].id != k.definition.id {
		return invalid()
	}
	return nil
}
func (m *Manager) selected(s Selection) (Registration, error) {
	if s == nil {
		return Registration{}, invalid()
	}
	name, id := s.selection()
	registration, ok := m.keys[name]
	if !ok || id == nil || registration.id != id {
		return Registration{}, invalid()
	}
	return registration, nil
}
func invalid() error { return safeerror.NewFault(fault.Invalid, "invalid setting declaration or data") }
