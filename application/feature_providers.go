package application

import (
	"context"
	"maps"
	"slices"

	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/audit"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/health/checks"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/metadata"
	"github.com/weiloon1234/Foundry-Go/notifications"
	"github.com/weiloon1234/Foundry-Go/settings"
	"github.com/weiloon1234/Foundry-Go/translations"
)

// ExtensionProvider names the module that registers the extension store under ExtensionKey. It exists
// only when extensions are enabled; list it in Requires to start after the store.
const ExtensionProvider foundation.ProviderID = "foundry.application.extensions"

// NotificationProvider names the module that registers the notification manager under NotificationKey. It
// exists only when notifications are enabled.
const NotificationProvider foundation.ProviderID = "foundry.application.notifications"

// AttachmentProvider names the module that registers the attachment manager under AttachmentKey. It exists
// only when attachments are enabled.
const AttachmentProvider foundation.ProviderID = "foundry.application.attachments"

// ReportProvider names the module that registers the datatable report manager under ReportKey. It exists only
// when reports are enabled.
const ReportProvider foundation.ProviderID = "foundry.application.reports"

// LocaleProvider names the module that registers the locale catalog under LocaleKey. It exists only when
// locales are enabled.
const LocaleProvider foundation.ProviderID = "foundry.application.locales"

// HealthProvider names the module that registers the readiness registry under HealthKey. It exists only
// when health is enabled; list it in Requires to start after the registry.
const HealthProvider foundation.ProviderID = "foundry.application.health"

// AuditProvider names the module that registers the audit recorder under AuditKey. It exists only when
// audit is enabled; list it in Requires to start after the recorder.
const AuditProvider foundation.ProviderID = "foundry.application.audit"

// ExtensionKey resolves the model extension store; it exists only when features.extensions is enabled.
// Services.ExtensionStore resolves it.
var ExtensionKey = foundation.NewKey[*extensions.Store](string(ExtensionProvider))

// SettingsKey resolves the manager of the declared application settings; it exists only when
// features.extensions is enabled. Services.Settings resolves it.
var SettingsKey = foundation.NewKey[*settings.Manager]("foundry.application.settings")

// MetadataKey resolves the manager of the declared model metadata; it exists only when features.extensions is
// enabled. Services.Metadata resolves it.
var MetadataKey = foundation.NewKey[*metadata.Manager]("foundry.application.metadata")

// TranslationKey resolves the manager of translated model fields; it exists only when both
// features.extensions and features.locales are enabled. Services.Translations resolves it.
var TranslationKey = foundation.NewKey[*translations.Manager]("foundry.application.translations")

// NotificationKey resolves the notification manager; it exists only when notifications are enabled.
// Services.Notifications resolves it.
var NotificationKey = foundation.NewKey[*notifications.Manager](string(NotificationProvider))

// AttachmentKey resolves the attachment manager; it exists only when attachments are enabled.
// Services.Attachments resolves it.
var AttachmentKey = foundation.NewKey[*attachments.Manager](string(AttachmentProvider))

// ReportKey resolves the datatable report manager; it exists only when reports are enabled. Services.Reports
// resolves it.
var ReportKey = foundation.NewKey[*datatable.Manager](string(ReportProvider))

// LocaleKey resolves the locale catalog; it exists only when locales are enabled. Services.Locales resolves
// it.
var LocaleKey = foundation.NewKey[*i18n.Catalog](string(LocaleProvider))

// HealthKey resolves the readiness registry registered by HealthProvider; it exists only when health is
// enabled.
var HealthKey = foundation.NewKey[*health.Registry](string(HealthProvider))

// AuditKey resolves the audit recorder, for callers that manage their own transaction; it exists only when
// audit is enabled. Services.Audit resolves it.
var AuditKey = foundation.NewKey[*audit.Recorder](string(AuditProvider))

func registerFeatures(ctx context.Context, builder *foundation.Builder, settings Settings, source clock.Clock, constructors []Features, models []slots.Declaration, keys *encryption.Keyring) error {
	if len(constructors) > 128 {
		return safeerror.NewFault(fault.Invalid, "too many feature declaration constructors")
	}
	s := settings.Features
	builder.Register(foundation.Module{Name: FeatureDeclarationsProvider, Requires: []foundation.ProviderID{Provider}, OnRegister: func(r *foundation.Registrar) error {
		return foundation.Factory(r, featureDeclarationsKey, func(r foundation.Resolver) (FeatureDeclarations, error) {
			return mergeFeatures(r, s, constructors, models)
		})
	}})
	registerEncryption(builder, keys)
	registerAuth(builder, s.Auth, source)
	registerIdempotency(builder, s.Idempotency, settings.Services.Namespace)
	if s.Locales.Enabled {
		builder.Register(foundation.Module{Name: LocaleProvider, Requires: []foundation.ProviderID{FeatureDeclarationsProvider}, OnRegister: func(r *foundation.Registrar) error {
			return foundation.Factory(r, LocaleKey, func(r foundation.Resolver) (*i18n.Catalog, error) {
				d, err := foundation.Resolve(r, featureDeclarationsKey)
				if err != nil {
					return nil, err
				}
				locales, err := i18n.NewLocaleSet(s.Locales.Default, s.Locales.Locales...)
				if err != nil {
					return nil, err
				}
				definitions := append(MessageDefinitions(), d.Messages...)
				return i18n.NewCatalog(ctx, locales, i18n.CatalogOptions{Fallback: s.Locales.Default}, definitions, d.Catalog)
			})
		}})
	}
	if s.Extensions.Enabled {
		registerExtensions(builder, s, source, models, slices.Sorted(maps.Keys(settings.Services.Database.Connections)))
	}
	if s.Notifications.Enabled {
		c := s.Notifications
		builder.Register(notifications.Module(NotificationProvider, NotificationKey, []foundation.ProviderID{FeatureDeclarationsProvider, infrastructure.DatabaseProvider(c.Database)}, func(r foundation.Resolver) (*notifications.Manager, error) {
			db, err := foundation.Resolve(r, infrastructure.DatabaseKey(c.Database))
			if err != nil {
				return nil, err
			}
			d, err := foundation.Resolve(r, featureDeclarationsKey)
			if err != nil {
				return nil, err
			}
			registry, err := notifications.NewRegistry(d.Notifications...)
			if err != nil {
				return nil, err
			}
			return notifications.New(db, registry, notifications.Config{Schema: c.Schema, Clock: source, MaxActive: c.MaxActive, Timeout: c.Timeout})
		}))
	}
	if s.Audit.Enabled {
		builder.Register(foundation.Module{Name: AuditProvider, Requires: []foundation.ProviderID{infrastructure.DatabaseProvider(s.Audit.Database)}, OnRegister: func(r *foundation.Registrar) error {
			if err := foundation.Factory(r, AuditKey, func(foundation.Resolver) (*audit.Recorder, error) { return audit.New(s.Audit.Config) }); err != nil {
				return err
			}
			return foundation.Factory(r, AuditScopeKey, func(resolver foundation.Resolver) (*audit.Scope, error) {
				recorder, err := foundation.Resolve(resolver, AuditKey)
				if err != nil {
					return nil, err
				}
				db, err := foundation.Resolve(resolver, infrastructure.DatabaseKey(s.Audit.Database))
				if err != nil {
					return nil, err
				}
				return audit.NewScope(db, s.Audit.Schema, recorder)
			})
		}})
	}
	if s.Attachments.Enabled {
		requires := []foundation.ProviderID{FeatureDeclarationsProvider, ExtensionProvider, Provider}
		if s.Locales.Enabled {
			requires = append(requires, LocaleProvider)
		}
		builder.Register(attachments.Module(AttachmentProvider, AttachmentKey, requires, func(r foundation.Resolver) (*attachments.Manager, error) {
			store, err := foundation.Resolve(r, ExtensionKey)
			if err != nil {
				return nil, err
			}
			services, err := FromResolver(r)
			if err != nil {
				return nil, err
			}
			d, err := foundation.Resolve(r, featureDeclarationsKey)
			if err != nil {
				return nil, err
			}
			dependencies := attachments.Dependencies{Store: store, Disks: services.Storage, Image: services.image}
			if s.Locales.Enabled {
				dependencies.Locales, err = foundation.Resolve(r, LocaleKey)
				if err != nil {
					return nil, err
				}
			}
			return attachments.New(dependencies, s.Attachments.Config, d.Attachments...)
		}))
	}
	if s.Reports.Enabled {
		c := s.Reports
		requires := []foundation.ProviderID{FeatureDeclarationsProvider, infrastructure.DatabaseProvider(c.Database)}
		if s.Locales.Enabled {
			requires = append(requires, LocaleProvider)
		}
		builder.Register(datatable.Module(ReportProvider, ReportKey, requires, func(r foundation.Resolver) (*datatable.Manager, error) {
			db, err := foundation.Resolve(r, infrastructure.DatabaseKey(c.Database))
			if err != nil {
				return nil, err
			}
			d, err := foundation.Resolve(r, featureDeclarationsKey)
			if err != nil {
				return nil, err
			}
			dependencies := datatable.Dependencies{Database: db}
			if s.Locales.Enabled {
				catalog, err := foundation.Resolve(r, LocaleKey)
				if err != nil {
					return nil, err
				}
				dependencies.Locales = catalog
				dependencies.Labels = catalog.Label
			}
			return datatable.New(dependencies, c.Config, d.Reports...)
		}))
	}
	if s.Health.Enabled {
		requires := []foundation.ProviderID{FeatureDeclarationsProvider, Provider}
		realtime := settings.Realtime.Enabled && s.Health.ConfiguredConnections
		if realtime {
			requires = append(requires, RealtimeProvider)
		}
		builder.Register(health.Module(HealthProvider, HealthKey, s.Health.Config, requires, func(r foundation.Resolver) ([]health.Probe, error) {
			d, err := foundation.Resolve(r, featureDeclarationsKey)
			if err != nil {
				return nil, err
			}
			services, err := FromResolver(r)
			if err != nil {
				return nil, err
			}
			probes := d.Readiness
			if s.Health.ConfiguredConnections {
				if services.Databases != nil {
					for _, name := range services.Databases.Names() {
						db, err := services.Databases.Connection(name)
						if err != nil {
							return nil, err
						}
						probes = append(probes, db.ReadinessProbes(health.ProbeID("database."+string(name)+".primary"), health.ProbeID("database."+string(name)+".read"))...)
					}
				}
				if services.Redis != nil {
					for _, name := range services.Redis.Names() {
						client, err := services.Redis.Connection(name)
						if err != nil {
							return nil, err
						}
						probes = append(probes, health.Probe{ID: health.ProbeID("redis." + string(name)), Check: client.Ping})
					}
				}
				if realtime {
					hub, err := services.RealtimeHub()
					if err != nil {
						return nil, err
					}
					probes = append(probes, health.Probe{ID: "realtime", Check: hub.Probe})
				}
			}
			if s.Health.ConfiguredStorage && services.Storage != nil {
				for _, id := range services.Storage.Disks() {
					disk, err := services.Storage.Disk(id)
					if err != nil {
						return nil, err
					}
					probe, err := checks.Disk(health.ProbeID("storage."+string(id)), disk, checks.DiskProbeKey())
					if err != nil {
						return nil, err
					}
					probes = append(probes, probe)
				}
			}
			if s.Health.ConfiguredMail && services.Mailers != nil {
				for _, name := range services.Mailers.Names() {
					mailer, err := services.Mailers.Mailer(name)
					if err != nil {
						return nil, err
					}
					probe, err := checks.Mailer(health.ProbeID("mail."+string(name)), mailer)
					if err != nil {
						return nil, err
					}
					probes = append(probes, probe)
				}
			}
			return probes, nil
		}))
	}
	if s.Outbox.Enabled {
		return registerOutbox(builder, s.Outbox, source)
	}
	return nil
}

// ExtensionStore resolves the application's extension store.
func (s Services) ExtensionStore() (*extensions.Store, error) { return Resolve(s, ExtensionKey) }

// Settings resolves the application's settings manager.
func (s Services) Settings() (*settings.Manager, error) { return Resolve(s, SettingsKey) }

// Metadata resolves the application's metadata manager.
func (s Services) Metadata() (*metadata.Manager, error) { return Resolve(s, MetadataKey) }

// Translations resolves the application's translation manager.
func (s Services) Translations() (*translations.Manager, error) { return Resolve(s, TranslationKey) }

// Notifications resolves the application's notification manager.
func (s Services) Notifications() (*notifications.Manager, error) { return Resolve(s, NotificationKey) }

// Attachments resolves the application's attachment manager.
func (s Services) Attachments() (*attachments.Manager, error) { return Resolve(s, AttachmentKey) }

// Reports resolves the application's datatable manager.
func (s Services) Reports() (*datatable.Manager, error) { return Resolve(s, ReportKey) }

// Locales resolves the application's locale catalog.
func (s Services) Locales() (*i18n.Catalog, error) { return Resolve(s, LocaleKey) }

// Health resolves the application's health registry.
func (s Services) Health() (*health.Registry, error) { return Resolve(s, HealthKey) }

// Audit resolves the application's audit recorder.
func (s Services) Audit() (*audit.Recorder, error) { return Resolve(s, AuditKey) }

// ModelExtensions returns the managers bound model extension slots use,
// resolving only enabled features. Bind it once in a constructor with
// models.<Model>Extensions.From(runtime).
func (s Services) ModelExtensions() (slots.Runtime, error) {
	if !s.features.Extensions.Enabled {
		return slots.Runtime{}, safeerror.NewFault(fault.Missing, "model extensions require features.extensions")
	}
	var runtime slots.Runtime
	var err error
	if runtime.Store, err = s.ExtensionStore(); err != nil {
		return slots.Runtime{}, err
	}
	if runtime.Metadata, err = s.Metadata(); err != nil {
		return slots.Runtime{}, err
	}
	if s.features.Locales.Enabled {
		if runtime.Translations, err = s.Translations(); err != nil {
			return slots.Runtime{}, err
		}
	}
	if s.features.Attachments.Enabled {
		if runtime.Attachments, err = s.Attachments(); err != nil {
			return slots.Runtime{}, err
		}
	}
	return runtime, nil
}

// validateModelExtensions names the owner whose slots need a disabled feature
// before any resource is acquired.
func validateModelExtensions(s FeatureSettings, models []slots.Declaration) error {
	for _, declaration := range models {
		parts, owner := declaration.Parts(), string(declaration.Owner().Name())
		switch {
		case !s.Extensions.Enabled:
			return safeerror.NewFault(fault.Invalid, "model extension owner "+owner+" requires features.extensions")
		case len(parts.Translations) > 0 && !s.Locales.Enabled:
			return safeerror.NewFault(fault.Invalid, "model extension owner "+owner+" declares translated slots, which require features.locales")
		case len(parts.Attachments) > 0 && !s.Attachments.Enabled:
			return safeerror.NewFault(fault.Invalid, "model extension owner "+owner+" declares attachment slots, which require features.attachments")
		}
	}
	return nil
}
