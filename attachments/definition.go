// Package attachments owns typed model collections and recoverable storage
// workflows. Applications declare policy once and pass typed owner references.
package attachments

import (
	"context"
	"fmt"
	"mime"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Name identifies an attachment collection within its declared owner scope.
type Name string

// Cardinality selects a single-file or multiple-file collection.
type Cardinality uint8

const (
	// Single makes a collection hold at most one file; Policy.MaxFiles must then be 1 (or omitted).
	Single Cardinality = iota + 1
	// Multiple makes a collection hold several files, up to Policy.MaxFiles (100 when omitted).
	Multiple
)
const (
	// MaxBufferedBytes bounds image processing and byte-returning helpers.
	MaxBufferedBytes int64 = 64 << 20
	// MaxCollectionFiles is the largest Policy.MaxFiles and the longest order Reorder accepts.
	MaxCollectionFiles = 256
	// MaxOwnerIntents is the most attachment records one owner may hold across all its collections. Every record counts,
	// also an unfinished upload or a pending cleanup, except cleaned and retained ones. An upload beyond it fails with
	// fault.Conflict.
	MaxOwnerIntents = 4096
	// MaxPropertiesBytes is the longest JSON text accepted as one file's properties, by an upload and by SetProperties.
	MaxPropertiesBytes = 64 << 10
)

// Policy declares storage, cardinality, accepted media, resource bounds and image
// processing for a collection.
type Policy struct {
	// Disk declares the storage disk that holds the files. It is resolved against the configured disks when the collection is registered.
	Disk storage.Declaration
	// Cardinality is Single or Multiple; a collection declared with Define needs one of them. A slot takes it from its slot type and refuses a different value.
	Cardinality Cardinality
	// Localized keeps a separate set of files per locale, selected with ForLocale. A slot refuses it, and registration requires a valid locale catalog.
	Localized bool
	// MaxFiles is the most files one collection (one locale when Localized) may hold: 1 for Single and 100 for Multiple when zero, at most MaxCollectionFiles. A write that would exceed it is refused. After the value is lowered, files stored above it stay readable and only further appends are refused.
	MaxFiles int
	// MaxBytes is the largest upload accepted, 8 MiB when zero and at least 1 otherwise. With Image or Variants it may not exceed MaxBufferedBytes.
	MaxBytes int64
	// MaxStoredBytes is the largest file stored after any Image processing, MaxBytes when zero. A larger result is refused with a storage limit failure.
	MaxStoredBytes int64
	// Accepted lists the media types a file may have, each a bare type without parameters, at most 32 and no duplicates, compared with the type detected from the bytes. It must be empty with AnyMedia, and may be empty only with AnyMedia or Image.
	Accepted []storage.MediaType
	// AnyMedia accepts every detected media type instead of an Accepted list, and is refused together with Accepted or
	// Variants. With Image set the input must still be a readable image.
	AnyMedia bool
	// Image, when set, runs each upload through the imaging plan and stores the re-encoded result; unset stores the bytes as uploaded. The plan must be valid.
	Image value.Optional[imaging.Plan]
	// Variants are named derived images (for example thumbnails) generated
	// from each ready original and stored beside it. They require image input:
	// an Image plan or an Accepted list of decodable image types.
	Variants []Variant
	// InlineActiveContent allows public URLs and inline signed links for
	// script-capable files (SVG, HTML, XML, JavaScript). By default public URLs
	// are refused and signed links force a download disposition, because such
	// files served inline run scripts in the serving origin (stored XSS). Only
	// set it when that origin is isolated and cookie-less.
	InlineActiveContent bool
}

func (p Policy) normalized() Policy {
	p.Accepted = slices.Clone(p.Accepted)
	p.Variants = slices.Clone(p.Variants)
	if p.MaxBytes == 0 {
		p.MaxBytes = 8 << 20
	}
	if p.MaxStoredBytes == 0 {
		p.MaxStoredBytes = p.MaxBytes
	}
	if p.MaxFiles == 0 {
		if p.Cardinality == Single {
			p.MaxFiles = 1
		} else {
			p.MaxFiles = 100
		}
	}
	return p
}

// Validate checks explicit policy bounds, cardinality, media declarations and image
// plans without resolving services.
func (p Policy) Validate() error {
	if err := p.Disk.Validate(); err != nil {
		return err
	}
	if p.Cardinality != Single && p.Cardinality != Multiple || p.MaxFiles < 1 || p.MaxFiles > MaxCollectionFiles || p.Cardinality == Single && p.MaxFiles != 1 || p.MaxBytes < 1 || p.MaxStoredBytes < 1 || len(p.Accepted) > 32 || p.AnyMedia && len(p.Accepted) > 0 {
		return invalid()
	}
	if (p.Image.IsSet() || len(p.Variants) > 0) && (p.MaxBytes > MaxBufferedBytes || p.MaxStoredBytes > MaxBufferedBytes) {
		return invalid()
	}
	if plan, ok := p.Image.Get(); ok {
		if err := plan.Validate(); err != nil {
			return err
		}
	} else if len(p.Accepted) == 0 && !p.AnyMedia {
		return invalid()
	}
	seen := map[storage.MediaType]bool{}
	for _, media := range p.Accepted {
		if media.Validate() != nil || seen[media] {
			return invalid()
		}
		parsed, parameters, err := mime.ParseMediaType(string(media))
		if err != nil || len(parameters) != 0 || parsed != string(media) {
			return invalid()
		}
		seen[media] = true
	}
	return p.validateVariants()
}

// BeforeContext contains detected metadata, not the caller-owned reader or a
// mutable image buffer. The application can authorize through Owner.Key().
type BeforeContext[M any, K comparable] struct {
	Owner      model.Reference[M, K]
	Collection Name
	Locale     value.Optional[i18n.LocaleID]
	Upload     UploadInfo
}

// Hooks execute in declaration order. AfterStored runs inside the ownership
// transaction after storage succeeds and can veto publication. External effects
// from that hook must use an ordinary transactional outbox or after-commit hook.
type Hook[M any, K comparable] struct {
	// Before, when set, runs before the upload is recorded or stored, with the metadata of the bytes to be stored.
	// An error, panic or Goexit refuses the upload. Slot Accepts checks do not call it.
	// A hook needs Before or AfterStored.
	Before func(context.Context, BeforeContext[M, K]) error
	// AfterStored, when set, receives the publishing transaction and the attachment, without variants, before commit.
	// With AddIn or ReplaceIn that is a savepoint of the caller's transaction, whose commit can still fail.
	AfterStored func(context.Context, *database.Tx, Attachment[M, K]) error
}
type declarationID struct{ nonzero byte }

// Collection is an immutable typed declaration with optional locale and borrowed queue
// bindings.
type Collection[M any, K comparable] struct {
	definition   *definition[M, K]
	locale       value.Optional[i18n.LocaleID]
	queue        *Queue
	variantQueue *VariantQueue
}
type definition[M any, K comparable] struct {
	owner  extensions.Owner[M, K]
	name   Name
	policy Policy
	hooks  []Hook[M, K]
	id     *declarationID
}

// Define snapshots policy slices and hooks into a typed collection declaration;
// validation is deferred.
func Define[M any, K comparable](owner extensions.Owner[M, K], name Name, policy Policy, hooks ...Hook[M, K]) Collection[M, K] {
	return Collection[M, K]{definition: &definition[M, K]{owner: owner, name: name, policy: policy.normalized(), hooks: slices.Clone(hooks), id: &declarationID{}}}
}

// Name returns the declared name, or an empty name for a zero collection.
func (c Collection[M, K]) Name() Name {
	if c.definition == nil {
		return ""
	}
	return c.definition.name
}

// Validate checks declaration identity, owner, hooks, locale, queues and policy.
func (c Collection[M, K]) Validate() error {
	if c.definition == nil || !identifier.Semantic(string(c.Name())) || len(c.definition.hooks) > 16 {
		return invalid()
	}
	if err := c.definition.owner.Validate(); err != nil {
		return err
	}
	for _, hook := range c.definition.hooks {
		if hook.Before == nil && hook.AfterStored == nil {
			return invalid()
		}
	}
	if locale, ok := c.locale.Get(); ok {
		if !c.definition.policy.Localized || locale.Validate() != nil {
			return invalid()
		}
	}
	if c.queue != nil {
		if err := c.queue.Validate(); err != nil {
			return err
		}
	}
	if c.variantQueue != nil {
		if err := c.variantQueue.Validate(); err != nil {
			return err
		}
		if len(c.definition.policy.Variants) == 0 {
			return invalid()
		}
	}
	return c.definition.policy.Validate()
}

// ForLocale returns a collection selecting locale; validation rejects locale selection
// for nonlocalized policies.
func (c Collection[M, K]) ForLocale(locale i18n.LocaleID) Collection[M, K] {
	c.locale = value.Set(locale)
	return c
}

// WithReconciliation binds ordinary job/outbox publication after service
// assembly without changing this collection's registered policy or identity.
func (c Collection[M, K]) WithReconciliation(queue Queue) Collection[M, K] {
	c.queue = &queue
	return c
}

// Format writes a label without exposing collection internals.
func (Collection[M, K]) Format(s fmt.State, _ rune) {
	_, _ = s.Write([]byte("typed attachment collection"))
}
func (c Collection[M, K]) registrationKey() string {
	if c.definition == nil {
		return ""
	}
	return extensions.Digest(c.definition.owner.Scope(), string(c.Name()))
}

// Registration carries a collection declaration and its validation into manager
// construction.
type Registration struct {
	key      string
	id       *declarationID
	owner    extensions.OwnerName
	name     Name
	policy   Policy
	validate func(*extensions.Registry) error
}

// Registration returns a manager registration; zero and locale-selected collections
// return an invalid registration.
func (c Collection[M, K]) Registration() Registration {
	if c.definition == nil || c.locale.IsSet() {
		return Registration{}
	}
	return Registration{key: c.registrationKey(), id: c.definition.id, owner: c.definition.owner.Name(), name: c.Name(), policy: c.definition.policy, validate: func(r *extensions.Registry) error {
		if err := c.Validate(); err != nil {
			return err
		}
		return c.definition.owner.Check(r)
	}}
}
func (c Collection[M, K]) check(m *Manager) error {
	if err := c.checkRegistered(m); err != nil {
		return err
	}
	if c.definition.policy.Localized != c.locale.IsSet() {
		return invalid()
	}
	return nil
}
func (c Collection[M, K]) checkRegistered(m *Manager) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if m.collections[c.registrationKey()].id != c.definition.id {
		return invalid()
	}
	return c.definition.owner.Check(m.store.Registry())
}
func (c Collection[M, K]) localeName(ctx context.Context, m *Manager) (string, error) {
	if !c.definition.policy.Localized {
		return "", nil
	}
	locale, ok := c.locale.Get()
	if !ok {
		return "", invalid()
	}
	catalog, err := i18n.SnapshotLocales(ctx, m.locales)
	if err != nil {
		return "", err
	}
	if !catalog.Contains(locale) {
		return "", invalid()
	}
	return string(locale), nil
}
func invalid() error {
	return attachmentFailure(fault.Invalid, "invalid attachment collection, operation or data")
}

// attachmentFailure snapshots diagnostics before the fault becomes inspectable.
func attachmentFailure(code fault.Code, message string) error {
	return safeerror.NewFault(code, message)
}
