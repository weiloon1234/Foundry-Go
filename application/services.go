package application

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/logging"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Provider names the module that registers Services. List it in Requires from a module that resolves Services.
const Provider foundation.ProviderID = "foundry.application"

// ImageProvider names the module that registers the image engine under ImageKey. It exists only when
// image.enabled is set.
const ImageProvider foundation.ProviderID = "foundry.application.image"

// RouterProvider names the module that registers the router under RouterKey. It exists only when HTTP is
// enabled.
const RouterProvider foundation.ProviderID = "foundry.application.router"

// HTTPProvider names the module that registers the HTTP server under HTTPKey and its kernel. It exists only
// when HTTP is enabled.
const HTTPProvider foundation.ProviderID = "foundry.application.http"

var servicesKey = foundation.NewKey[Services]("foundry.application.services")

// ImageKey resolves the image engine; it exists only when image.enabled is set. Services.Image returns the
// same engine.
var ImageKey = foundation.NewKey[*imaging.Engine]("foundry.application.image")

// RouterKey resolves the HTTP router registered by RouterProvider; it exists only when HTTP is enabled.
var RouterKey = foundation.NewKey[*http.Router]("foundry.application.router")

// HTTPKey resolves the HTTP server; it exists only when HTTP is enabled.
var HTTPKey = foundation.NewKey[*http.Server]("foundry.application.http")

// Services is a constructor input, never a request context value. Ordinary
// constructors receive concrete default/named handles from its typed accessors.
// Resolve is the explicit extension boundary for application-specific services.
type Services struct {
	// Services holds the configured connections (databases, Redis, disks, caches, mailers, jobs and more);
	// its fields and accessors are promoted.
	*infrastructure.Services
	// Logger writes to the default log channel, or is the logger passed with WithLogger.
	Logger *slog.Logger
	// Logs resolves the configured log channels by name.
	Logs *logging.Channels
	// LogFiles borrows the existing logger owner for authorized file controls.
	LogFiles *logging.ChannelSet
	image    *imaging.Engine
	resolver foundation.Resolver
	features FeatureSettings
	clock    clock.Clock
	dates    temporal.Service
	calendar schedule.Calendar
	recorder *observability.Recorder
}

// Time provides the application's clock and timezone-bound date helpers.
func (s Services) Time() temporal.Service { return s.dates }

// Calendar constructs schedule declarations inheriting the application timezone.
func (s Services) Calendar() schedule.Calendar { return s.calendar }

// Image returns the image engine, or a missing fault if image processing is unconfigured.
func (s Services) Image() (*imaging.Engine, error) {
	if s.image == nil {
		return nil, safeerror.NewFault(fault.Missing, "image processing is not configured")
	}
	return s.image, nil
}

// FromResolver provides constructor services bound to this active resolver.
// Custom provider factories use it while constructing concrete domain handles.
// Retaining constructor services does not extend the resolver's lifetime;
// App.Resources uses the application's frozen runtime resolver instead.
func FromResolver(r foundation.Resolver) (Services, error) {
	services, err := foundation.Resolve(r, servicesKey)
	if err != nil {
		return Services{}, err
	}
	services.resolver = r
	return services, nil
}

// Resolve resolves a typed service from the application's resolver.
func Resolve[T any](s Services, key foundation.Key[T]) (T, error) {
	return foundation.Resolve(s.resolver, key)
}

// App retains the existing lifecycle and kernel contract. Each Build constructs
// independent resources. HTTPReady reports the actual bound listener address.
type App struct {
	queryObserver database.QueryObserver
	// App is the embedded foundation application, which supplies Start, Run, RunKernels, RunCLI, Shutdown and
	// State.
	*foundation.App
	resources  Services
	server     *http.Server
	migrations []applicationMigrationGroup
	databases  infrastructure.DatabaseSettings
	// encryption is the parsed application key ring that every database pool,
	// including RunDatabaseCommand's, uses for encrypted model fields.
	encryption *encryption.Keyring
	models     []slots.Declaration
}

// Models returns the model extension declarations registered with
// Builder.Models, for declaration inspection. The slice is an owned copy.
func (a *App) Models() []slots.Declaration {
	if a == nil {
		return nil
	}
	return slices.Clone(a.models)
}

// Resources returns the application's service accessors.
func (a *App) Resources() Services { return a.resources }

// HTTPReady waits for the HTTP server's ready address, returning a missing fault when HTTP is
// unavailable.
func (a *App) HTTPReady(ctx context.Context) (string, error) {
	if a == nil || a.server == nil {
		return "", safeerror.NewFault(fault.Missing, "HTTP is not configured")
	}
	return a.server.Ready(ctx)
}

// Migrations returns runnable targets, grouped by physical database and schema.
// Definitions contain only executable SQL and carry immutable disabled-history
// metadata understood by migrate.New. Boot never applies migrations.
func (a *App) Migrations() []infrastructure.MigrationTarget {
	if a == nil {
		return nil
	}
	var targets []infrastructure.MigrationTarget
	for _, group := range a.migrations {
		definitions := group.registry.RunnableDefinitions()
		if len(definitions) != 0 {
			targets = append(targets, infrastructure.MigrationTarget{Connection: group.Connections[0], Schema: group.Schema, Definitions: definitions})
		}
	}
	return targets
}

// MigrationHistory returns owned snapshots of every declared physical target,
// including schemas with only disabled definitions. RunDatabaseCommand uses
// this complete history for status, up, show and rollback.
func (a *App) MigrationHistory() []infrastructure.MigrationGroup {
	if a == nil {
		return nil
	}
	groups := make([]infrastructure.MigrationGroup, len(a.migrations))
	for i, group := range a.migrations {
		groups[i] = infrastructure.MigrationGroup{Connections: slices.Clone(group.Connections), Schema: group.Schema}
		for _, entry := range group.registry.Entries() {
			definition, _ := group.registry.Definition(entry.Key)
			groups[i].Definitions = append(groups[i].Definitions, definition)
		}
	}
	return groups
}

// Format writes a fixed label without exposing service values.
func (Services) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("application services")) }

// LogValue returns a fixed log label without exposing service values.
func (Services) LogValue() slog.Value { return slog.StringValue("application services") }

// Observability returns the application's observability recorder, which may be nil.
func (s Services) Observability() *observability.Recorder { return s.recorder }
