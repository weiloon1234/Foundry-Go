package application

import (
	sessionpg "github.com/weiloon1234/Foundry-Go/auth/session/postgres"
	tokenpg "github.com/weiloon1234/Foundry-Go/auth/token/postgres"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/notifications"
)

func prepareFeatureSettings(s Settings, source clock.Clock) (FeatureSettings, error) {
	f := s.Features
	if connections := s.Services.Database.Connections; len(connections) > 0 {
		// The features below take the default connection, so a wrong one is named here and not as theirs.
		if _, ok := connections[s.Services.Database.Default]; !ok {
			return f, namedservice.Unknown("services.database.default", s.Services.Database.Default, "services.database.connections")
		}
	}
	if f.Telemetry.Enabled {
		if f.Telemetry.Database == "" {
			f.Telemetry.Database = s.Services.Database.Default
		}
		if f.Telemetry.Schema == "" {
			f.Telemetry.Schema = s.Services.Database.Connections[f.Telemetry.Database].Primary.Schema
			if f.Telemetry.Schema == "" {
				f.Telemetry.Schema = "public"
			}
		}
		if err := validateTelemetrySettings(f.Telemetry, f.Observability); err != nil {
			return f, err
		}
	}
	// The prune command uses these defaults after a declaration is removed.
	if capture := &f.WebhookCapture; capture.Database == "" {
		capture.Database = s.Services.Database.Default
	}
	if capture := &f.WebhookCapture; capture.Schema == "" {
		capture.Schema = s.Services.Database.Connections[capture.Database].Primary.Schema
		if capture.Schema == "" {
			capture.Schema = "public"
		}
	}
	if f.WebhookCapture.declared {
		if err := f.WebhookCapture.Config.Validate(); err != nil {
			return f, err
		}
	}
	// Outbound capture exists whenever a database does, also while disabled,
	// so the migration set and the viewer never depend on the toggle.
	if capture := &f.OutboundCapture; capture.Database != "" || len(s.Services.Database.Connections) > 0 {
		capture.present = true
		if capture.Database == "" {
			capture.Database = s.Services.Database.Default
		}
		if capture.Schema == "" {
			capture.Schema = s.Services.Database.Connections[capture.Database].Primary.Schema
			if capture.Schema == "" {
				capture.Schema = "public"
			}
		}
		if err := capture.Config.Validate(); err != nil {
			return f, err
		}
	}
	for _, target := range featurePersistenceTargets(&f) {
		if !target.enabled {
			continue
		}
		if *target.connection == "" {
			*target.connection = s.Services.Database.Default
		}
		if _, ok := s.Services.Database.Connections[*target.connection]; !ok {
			return f, namedservice.Unknown(target.name+".database", *target.connection, "services.database.connections")
		}
		if !sqlname.Valid(*target.schema) {
			place := target.name
			// A feature without a schema of its own took that of its connection.
			if taken := s.Services.Database.Connections[*target.connection].Primary.Schema; taken != "" && taken == *target.schema && target.connection.Validate() == nil {
				place = "services.database.connections." + string(*target.connection) + ".primary.schema"
			}
			return f, safeerror.NewFault(fault.Invalid, place+" requires a valid PostgreSQL schema")
		}
	}
	if f.Auth.Sessions.Enabled || f.Auth.Tokens.Enabled {
		if err := f.Auth.Registry.Validate(); err != nil {
			return f, err
		}
	}
	if f.Auth.Sessions.Enabled {
		c := &f.Auth.Sessions
		if c.Config.Namespace == (keyspace.Namespace{}) {
			c.Config.Namespace = s.Services.Namespace
			c.Config.Namespace.Application += ".auth.sessions"
		}
		for _, err := range []error{c.Config.Validate(), (sessionpg.Config{Schema: c.Schema, Clock: source}).Validate()} {
			if err != nil {
				return f, err
			}
		}
		if len(f.Auth.Browser.Guards) < 1 || len(f.Auth.Browser.Guards) > 128 {
			return f, safeerror.NewFault(fault.Invalid, "browser auth requires bounded named guard policies")
		}
		if _, ok := f.Auth.Browser.Guards[f.Auth.Browser.Default]; !ok {
			return f, namedservice.Unknown("features.auth.browser.default", f.Auth.Browser.Default, "features.auth.browser.guards")
		}
		cookies := make(map[string]bool)
		for name, policy := range f.Auth.Browser.Guards {
			if err := namedservice.Validate(string(name)); err != nil {
				return f, err
			}
			if err := policy.runtime(source).Validate(); err != nil {
				return f, err
			}
			// Two browser actors must not overwrite one another's credentials.
			options := http.DefineCookie(policy.Cookie, http.SecretCookie(), policy.Options).Options()
			id := string(policy.Cookie) + "\x00" + options.Domain + "\x00" + options.Path
			if cookies[id] {
				return f, safeerror.NewFault(fault.Duplicate, "browser guard policies share a cookie scope")
			}
			cookies[id] = true
		}
	}
	if err := prepareMFA(&f.Auth.MFA, s, source); err != nil {
		return f, err
	}
	if f.Auth.Tokens.Enabled {
		c := &f.Auth.Tokens
		if c.Config.Namespace == (keyspace.Namespace{}) {
			c.Config.Namespace = s.Services.Namespace
			c.Config.Namespace.Application += ".auth.tokens"
		}
		for _, err := range []error{c.Config.Validate(), (tokenpg.Config{Schema: c.Schema, Clock: source}).Validate(), namedservice.Validate(string(f.Auth.DefaultTokenGuard))} {
			if err != nil {
				return f, err
			}
		}
	}
	if f.Idempotency.Enabled {
		if err := f.Idempotency.Config.Validate(); err != nil {
			return f, err
		}
	}
	if f.Events.Enabled {
		if err := f.Events.Config.Validate(); err != nil {
			return f, err
		}
	}
	if f.Extensions.Enabled {
		c := f.Extensions
		if err := (extensions.Config{Schema: c.Schema, Clock: source, MaxActive: c.MaxActive, Timeout: c.Timeout}).Validate(); err != nil {
			return f, err
		}
		f.Extensions = c
	}
	if f.Notifications.Enabled {
		c := f.Notifications
		if err := (notifications.Config{Schema: c.Schema, Clock: source, MaxActive: c.MaxActive, Timeout: c.Timeout}).Validate(); err != nil {
			return f, err
		}
		f.Notifications = c
	}
	if f.Audit.Enabled {
		if err := f.Audit.Config.Validate(); err != nil {
			return f, err
		}
	}
	if f.Outbox.Enabled {
		if err := f.Outbox.runtime(source).Validate(); err != nil {
			return f, err
		}
		if len(f.Outbox.Jobs) > 128 {
			return f, safeerror.NewFault(fault.Invalid, "too many configured job outboxes")
		}
		for name, destination := range f.Outbox.Jobs {
			if _, ok := s.Services.Jobs.Connections[name]; !ok {
				return f, namedservice.Unknown("features.outbox.jobs", name, "services.jobs.connections")
			}
			if err := destination.Validate(); err != nil {
				return f, err
			}
		}
	}
	if name := f.ExtensionCleanup.Jobs; name != "" {
		// The cleanup job is enqueued through the job connection's outbox and
		// cleans through the extension store.
		if !f.Extensions.Enabled || !f.Outbox.Enabled {
			return f, safeerror.NewFault(fault.Invalid, "features.extension_cleanup requires features.extensions and features.outbox")
		}
		if _, ok := f.Outbox.Jobs[name]; !ok {
			return f, safeerror.NewFault(fault.Missing, "features.extension_cleanup.jobs has no features.outbox.jobs destination")
		}
	}
	if f.Locales.Enabled {
		_, err := i18n.NewLocaleSet(f.Locales.Default, f.Locales.Locales...)
		if err != nil {
			return f, err
		}
	}
	if f.Attachments.Enabled {
		if !f.Extensions.Enabled || len(s.Services.Storage.Disks) == 0 {
			return f, safeerror.NewFault(fault.Missing, "attachments require model extensions and storage")
		}
		if err := f.Attachments.Config.Validate(); err != nil {
			return f, err
		}
	}
	if f.Reports.Enabled {
		if f.Reports.Config.TimeZone == "" {
			f.Reports.Config.TimeZone = s.TimeZone
		}
		if err := f.Reports.Config.Validate(); err != nil {
			return f, err
		}
	}
	if f.Health.Enabled {
		if err := f.Health.Config.Validate(); err != nil {
			return f, err
		}
	}
	return f, nil
}
