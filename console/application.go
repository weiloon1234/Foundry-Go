package console

import (
	"context"
	"path/filepath"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/seed"
	"github.com/weiloon1234/Foundry-Go/devserver"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Application declares what the console needs from one application. S is the
// application's settings type. Name, Defaults, Load, Framework and Compose are
// required. Every other field is optional, and a command that needs an absent
// field is not registered.
//
// Example: console.Application[config.Settings]{Name: "app.console", Defaults: config.Defaults, Load: load, Framework: framework, Compose: bootstrap.Compose}
type Application[S any] struct {
	// Name is the provider ID of the console's one-shot kernel.
	Name foundation.ProviderID
	// Defaults returns the settings used without any input. It performs no I/O.
	Defaults func() S
	// Load is the application's loader. It applies files, environment and
	// overrides and validates the result.
	Load func(Load[S]) (S, []config.Entry, error)
	// Framework returns the framework settings held inside the settings.
	Framework func(*S) *application.Settings
	// Compose declares the application on a new builder without building it.
	Compose func(S, ...application.Option) (*application.Builder, error)

	// Headless drops what only the running web server needs. The console applies
	// it to worker, scheduler and job processes, to Database, migration,
	// seeding, maintenance and contract commands, and to redis:keys and
	// deploy:storage-probe. serve, route:list, config:check, config:inspect and
	// Configured commands receive the settings without it. Nil changes nothing.
	Headless func(S) S
	// Background returns extra overrides for the configuration load of worker,
	// scheduler, schedule listing and job processes, such as those that the
	// application's own validation needs without a web server. publisher is
	// false for a process that must not publish realtime messages. After the
	// load, with or without this hook, the console disables the framework's HTTP
	// server, realtime hub and, without publisher, realtime publisher, and
	// applies Headless.
	Background func(publisher bool) []config.Override[S]
	// Kernel adjusts the settings of one long-lived process, such as its log
	// files, before serve, queue:work and schedule:work. Nil changes nothing.
	Kernel func(S, foundation.KernelKind) (S, error)
	// Contracts describes the client contracts of a built application. It adds
	// contracts:export and contracts:check.
	Contracts func(context.Context, *application.App, S) (Contracts, error)
	// Seeders returns the seeder registry. It adds db:seed and db:seed:list. With
	// token authentication enabled, db:seed accepts only the token database.
	// db:seed:list calls it with Defaults and a nil database, so constructing the
	// registry must not use either.
	Seeders func(context.Context, S, *database.DB) (*seed.Registry, error)
	// Development describes the local development processes. It adds dev.
	Development func(S) (Development, error)
	// Setup lists the runtime directories and example files of a new checkout.
	// It adds setup when it lists anything.
	Setup Setup
}

// Load is one configuration load requested from the application's loader.
type Load[S any] struct {
	// TOMLFile is the explicit TOML file, or empty.
	TOMLFile string
	// EnvFile is the explicit environment file, or empty.
	EnvFile string
	// Environment looks up variables. Nil means the process environment.
	Environment config.Lookup
	// Overrides are applied last.
	Overrides []config.Override[S]
}

// Contracts is what contracts:export and contracts:check publish.
type Contracts struct {
	// Manifest is the registered client manifest.
	Manifest *manifest.Manifest
	// Surfaces adds one client entry per surface.
	Surfaces []typescript.Surface
	// Title is the public API title used without --title.
	Title string
}

// Development describes what dev runs beside the server. The hook that returns
// it is called twice: first with Defaults, to read Toolchain, Environment and
// PortVariable, which prepare the configuration load; then with the loaded
// settings, for everything else. It must not acquire resources.
type Development struct {
	// Toolchain lists directories that must exist before dev does anything.
	Toolchain []DevelopmentTool
	// Environment holds NAME=value variables added to the server processes and
	// to the configuration load of dev.
	Environment []string
	// PortVariable is the variable that --port-base sets. Empty refuses the flag.
	PortVariable string
	// PortBase is the configured port base. dev keeps it in PortVariable so a
	// configuration reload does not move the server away from its helpers.
	PortBase uint16
	// Watched adds files, directories or globs that restart the server.
	Watched []string
	// Check runs with the project directory after a change and before the rebuild;
	// an error stops dev.
	Check func(root string) error
	// Commands are commands of this console kept running beside the server, such
	// as a worker. They run the server's rebuilt binary with its variables,
	// --config and --env-file, and restart with it.
	Commands []devserver.Command
	// Helpers are other processes kept running beside the server.
	Helpers []devserver.Helper
}

// DevelopmentTool is a directory dev requires, relative to the project.
type DevelopmentTool struct {
	// Directory must exist as a directory.
	Directory string
	// Missing is the error message when it does not.
	Missing string
}

// Setup lists what the setup command creates. Paths are relative to the project.
type Setup struct {
	// Directories are created in order with owner-only permissions, so a parent
	// comes before its children.
	Directories []string
	// Files are copied from their examples when the local file is absent.
	Files []SetupFile
}

// SetupFile is one local file copied from a committed example.
type SetupFile struct {
	// Example is the file to copy.
	Example string
	// Local is the file to create. An existing one is never replaced.
	Local string
}

func (a Application[S]) validate() error {
	if !identifier.Semantic(string(a.Name)) {
		return safeerror.NewFault(fault.Invalid, "console Application.Name must be a semantic provider ID")
	}
	for _, required := range []struct {
		field   string
		missing bool
	}{
		{"Defaults", a.Defaults == nil},
		{"Load", a.Load == nil},
		{"Framework", a.Framework == nil},
		{"Compose", a.Compose == nil},
	} {
		if required.missing {
			return safeerror.NewFault(fault.Invalid, "console Application."+required.field+" is required")
		}
	}
	paths := append([]string(nil), a.Setup.Directories...)
	for _, file := range a.Setup.Files {
		paths = append(paths, file.Example, file.Local)
	}
	for _, path := range paths {
		if !filepath.IsLocal(path) {
			return safeerror.NewFault(fault.Invalid, "console Application.Setup path "+path+" must be relative and inside the project")
		}
	}
	return nil
}
