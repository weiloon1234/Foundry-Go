package application

import (
	"context"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/metadata"
	"github.com/weiloon1234/Foundry-Go/notifications"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/settings"
	"github.com/weiloon1234/Foundry-Go/translations"
)

// FeatureDeclarations retains the framework's typed registration envelopes.
// This is an assembly boundary, never a dynamic runtime model/service container.
type FeatureDeclarations struct {
	// Owners declares model extension owners; those of Builder.Models are added for you. Enabling extensions
	// is required.
	Owners []extensions.Declaration
	// Settings registers application settings with the settings manager. Enabling extensions is required.
	Settings []settings.Registration
	// Metadata registers typed model metadata keys with the metadata manager. Enabling extensions is
	// required.
	Metadata []metadata.Registration
	// Translations registers translated model fields. Enabling both extensions and locales is required.
	Translations []translations.Registration
	// Attachments registers attachment declarations with the attachment manager. Enabling attachments is
	// required.
	Attachments []attachments.Registration
	// Notifications registers notification bindings with the notification manager. Enabling notifications is
	// required.
	Notifications []notifications.Registration
	// Reports registers datatable reports with the report manager. Enabling reports is required.
	Reports []datatable.Registration
	// Messages adds message definitions to the locale catalog. Enabling locales is required.
	Messages []i18n.MessageDefinition
	// Catalog supplies locale message templates by locale and message key. Declaring the same key for the
	// same locale in two Features constructors is refused when the declarations are merged. Enabling locales is required.
	Catalog map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template
	// Outbox adds the application's own publisher routes beside the job and event ones. Enabling the outbox
	// is required.
	Outbox []publisher.Route
	// Readiness adds dependency probes to the readiness registry, within features.health.config.max_probes.
	// Enabling health is required.
	Readiness []health.Probe
	// Pruning joins application stores to the maintenance schedule
	// (features.maintenance); it is ignored while that schedule is disabled.
	Pruning []Pruning
}

// CatalogDeclarations reads the translation trees of an application and returns
// them as Messages and Catalog for one Builder.Features constructor. messages
// are the application's definitions with parameters. Every other key of the trees
// becomes a definition without parameters, except the framework's own keys, which
// MessageDefinitions declares. Each tree has the layout of i18n.Load. A key that
// two trees write for one locale fails with fault.Duplicate.
// Example: application.CatalogDeclarations(ctx, locales, messages, shared, backend).
func CatalogDeclarations(ctx context.Context, locales i18n.LocaleCatalog, messages []i18n.MessageDefinition, trees ...fs.FS) (FeatureDeclarations, error) {
	declared := make(map[i18n.MessageKey]bool)
	for _, definition := range slices.Concat(MessageDefinitions(), messages) {
		declared[definition.Key] = true
	}
	catalog := make(map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template)
	var plain []i18n.MessageDefinition
	for _, tree := range trees {
		templates, err := i18n.ReadTemplates(ctx, tree, locales)
		if err != nil {
			return FeatureDeclarations{}, err
		}
		for locale, texts := range templates {
			if catalog[locale] == nil {
				catalog[locale] = make(map[i18n.MessageKey]i18n.Template, len(texts))
			}
			for key, template := range texts {
				if _, exists := catalog[locale][key]; exists {
					return FeatureDeclarations{}, safeerror.NewFault(fault.Duplicate, "two translation trees write message "+strconv.Quote(string(key))+" for locale "+strconv.Quote(string(locale)))
				}
				catalog[locale][key] = template
				if !declared[key] {
					declared[key] = true
					plain = append(plain, i18n.MessageDefinition{Key: key})
				}
			}
		}
	}
	slices.SortFunc(plain, func(a, b i18n.MessageDefinition) int { return strings.Compare(string(a.Key), string(b.Key)) })
	return FeatureDeclarations{Messages: slices.Concat(messages, plain), Catalog: catalog}, nil
}

// Features constructs feature declarations from application services.
type Features func(Services) (FeatureDeclarations, error)

// Models registers handwritten model extension declarations, constructed with
// slots.DeclareORM. Each registers its owner, its translated,
// attachment and metadata slots, and a hard-delete cleanup observer on every
// configured database connection: on the extension store's it cleans inside the
// deletion transaction, on another after the deletion commits, or through the
// features.extension_cleanup job.
func (b *Builder) Models(declarations ...slots.Declaration) *Builder {
	b.mutate(func() {
		for _, declaration := range declarations {
			if err := declaration.Validate(); err != nil {
				b.state.err = err
				return
			}
		}
		b.state.models = append(b.state.models, declarations...)
	})
	return b
}

// Features adds a feature constructor, recording an invalid fault if it is nil.
func (b *Builder) Features(construct Features) *Builder {
	b.mutate(func() {
		if construct == nil {
			b.state.err = safeerror.NewFault(fault.Invalid, "nil feature declarations")
			return
		}
		b.state.features = append(b.state.features, construct)
	})
	return b
}

// FeatureDeclarationsProvider names the module that merges the declarations of every Builder.Features
// constructor and of Builder.Models. It is always registered.
const FeatureDeclarationsProvider foundation.ProviderID = "foundry.application.feature-declarations"

var featureDeclarationsKey = foundation.NewKey[FeatureDeclarations](string(FeatureDeclarationsProvider))

func mergeFeatures(r foundation.Resolver, s FeatureSettings, constructors []Features, models []slots.Declaration) (FeatureDeclarations, error) {
	var result FeatureDeclarations
	for _, declaration := range models {
		parts := declaration.Parts()
		result.Owners = append(result.Owners, declaration.Owner())
		result.Metadata = append(result.Metadata, parts.Metadata...)
		result.Translations = append(result.Translations, parts.Translations...)
		result.Attachments = append(result.Attachments, parts.Attachments...)
	}
	services, err := FromResolver(r)
	if err != nil {
		return result, err
	}
	for _, construct := range constructors {
		d, err := construct(services)
		if err != nil {
			return result, err
		}
		result.Owners = append(result.Owners, d.Owners...)
		result.Settings = append(result.Settings, d.Settings...)
		result.Metadata = append(result.Metadata, d.Metadata...)
		result.Translations = append(result.Translations, d.Translations...)
		result.Attachments = append(result.Attachments, d.Attachments...)
		result.Notifications = append(result.Notifications, d.Notifications...)
		result.Reports = append(result.Reports, d.Reports...)
		result.Messages = append(result.Messages, d.Messages...)
		result.Outbox = append(result.Outbox, d.Outbox...)
		result.Readiness = append(result.Readiness, d.Readiness...)
		result.Pruning = append(result.Pruning, d.Pruning...)
		if result.Catalog == nil {
			result.Catalog = make(map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template)
		}
		for locale, messages := range d.Catalog {
			if result.Catalog[locale] == nil {
				result.Catalog[locale] = make(map[i18n.MessageKey]i18n.Template)
			}
			for key, template := range messages {
				if _, exists := result.Catalog[locale][key]; exists {
					return result, safeerror.NewFault(fault.Duplicate, "locale "+strconv.Quote(string(locale))+" declares message "+strconv.Quote(string(key))+" twice")
				}
				result.Catalog[locale][key] = template
			}
		}
	}
	for _, requirement := range []struct {
		declared, enabled bool
		kind, key         string
	}{
		{len(result.Owners) > 0, s.Extensions.Enabled, "model extension owner", "features.extensions.enabled"},
		{len(result.Settings) > 0, s.Extensions.Enabled, "settings", "features.extensions.enabled"},
		{len(result.Metadata) > 0, s.Extensions.Enabled, "metadata", "features.extensions.enabled"},
		{len(result.Translations) > 0, s.Extensions.Enabled, "translation", "features.extensions.enabled"},
		{len(result.Translations) > 0, s.Locales.Enabled, "translation", "features.locales.enabled"},
		{len(result.Messages) > 0, s.Locales.Enabled, "message", "features.locales.enabled"},
		{len(result.Catalog) > 0, s.Locales.Enabled, "message catalog", "features.locales.enabled"},
		{len(result.Attachments) > 0, s.Attachments.Enabled, "attachment", "features.attachments.enabled"},
		{len(result.Notifications) > 0, s.Notifications.Enabled, "notification", "features.notifications.enabled"},
		{len(result.Reports) > 0, s.Reports.Enabled, "report", "features.reports.enabled"},
		{len(result.Outbox) > 0, s.Outbox.Enabled, "outbox route", "features.outbox.enabled"},
		{len(result.Readiness) > 0, s.Health.Enabled, "readiness probe", "features.health.enabled"},
	} {
		if requirement.declared && !requirement.enabled {
			return result, safeerror.NewFault(fault.Invalid, requirement.kind+" declarations require "+requirement.key)
		}
	}
	return result, nil
}
