package console

import (
	"bytes"
	"context"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/deployment"
	"github.com/weiloon1234/Foundry-Go/devserver"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/logging"
)

// Console runs the commands of one application in one project directory.
type Console[S any] struct {
	root     string
	app      Application[S]
	commands []Command[S]

	detectRuntime func() (deployment.Runtime, bool, error)
	enterRuntime  func(deployment.Runtime, []string) error
	child         func(context.Context, string, string, []string, cli.Streams) error
	supervise     func(context.Context, devserver.Options, cli.Streams) error
}

// New validates the application declaration and registers the built-in and
// application commands. It loads no configuration. A duplicate command name is
// refused by name.
//
// Example: commands, err := console.New(root, app, createUser)
func New[S any](root string, app Application[S], commands ...Command[S]) (*Console[S], error) {
	if err := app.validate(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, safeerror.NewFault(fault.Invalid, "cannot resolve project directory")
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, safeerror.NewFault(fault.Invalid, "project directory does not exist")
	}
	app.Setup = Setup{Directories: slices.Clone(app.Setup.Directories), Files: slices.Clone(app.Setup.Files)}
	c := &Console[S]{root: abs, app: app, commands: slices.Clone(commands), detectRuntime: deployment.Detect, enterRuntime: deployment.Runtime.Enter, child: runChild, supervise: devserver.Run}
	if _, err := c.session(configArgs{}); err != nil {
		return nil, err
	}
	return c, nil
}

// Main runs the console of the current directory with the process arguments and
// streams, cancels on an interrupt or SIGTERM, reports the error and returns the
// exit code. A command that ends because of the signal, without another error,
// writes nothing and exits with 130. Main owns standard input, which
// cancellation closes.
//
// Example: func main() { os.Exit(int(console.Main(app, createUser))) }
func Main[S any](app Application[S], commands ...Command[S]) cli.ExitCode {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// why: this process owns stdin; closing it ends a pending read where the
	// descriptor allows that. ReadPassword stops waiting in every case.
	stopInput := context.AfterFunc(ctx, func() { _ = os.Stdin.Close() })
	defer stopInput()
	root, err := os.Getwd()
	if err == nil {
		var console *Console[S]
		console, err = New(root, app, commands...)
		if err == nil {
			err = console.Run(ctx, os.Args[1:], cli.Streams{In: os.Stdin, Out: os.Stdout, Err: os.Stderr})
		}
	}
	if interrupted := ctx.Err(); interrupted != nil {
		// why: whoever sent the signal knows of it; only what failed besides it is news.
		if err == nil || err == interrupted {
			return cli.Interrupted
		}
		if cli.Status(err) != cli.Interrupted {
			err = safeerror.Join("console interrupted", err, interrupted)
		}
	}
	return Report(os.Stderr, err)
}

// session is the state of one Run: the deployment's default configuration files
// and the database selection of the parsed command.
type session[S any] struct {
	console  *Console[S]
	defaults configArgs
	plan     *databasePlan[S]
	catalog  *catalog
}

func (c *Console[S]) session(defaults configArgs) (*session[S], error) {
	s := &session[S]{console: c, defaults: defaults}
	entries := s.builtins()
	for _, declared := range c.commands {
		if declared.build == nil {
			return nil, safeerror.NewFault(fault.Invalid, "console command was not declared with Standalone, Configured or Database")
		}
		entries = append(entries, declared.build(s))
	}
	var err error
	s.catalog, err = newCatalog(entries...)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Run parses args, then runs the selected command. Arguments are parsed before
// configuration is loaded or a resource is acquired. Help and results go to
// streams.Out; usage errors and diagnostics go to streams.Err. A release
// installed by the deployment tool enters its runtime unless args select
// configuration files.
func (c *Console[S]) Run(ctx context.Context, args []string, streams cli.Streams) error {
	if err := streams.Validate(); err != nil {
		return err
	}
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "console requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	originalArgs := args
	args = slices.Clone(args)
	catalogOnly := len(args) == 0
	if len(args) == 2 && args[0] == "help" {
		if args[1] == "--help" || args[1] == "-h" || args[1] == "help" {
			catalogOnly = true
		} else {
			args = []string{args[1], "--help"}
		}
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		catalogOnly = true
	}
	var defaults configArgs
	if !catalogOnly && !hasConfigurationFlags(originalArgs) {
		runtime, ok, err := c.detectRuntime()
		if err != nil {
			return err
		}
		if ok {
			if err := c.enterRuntime(runtime, originalArgs); err != nil {
				return err
			}
			defaults = configArgs{Config: runtime.ConfigFile, EnvFile: runtime.EnvFile}
		}
	}
	s, err := c.session(defaults)
	if err != nil {
		return err
	}
	if catalogOnly {
		return s.catalog.help(streams.Out)
	}
	var output bytes.Buffer
	var runtimeConfig configArgs
	// why: the maintenance flag precedes the command name, and the commands below
	// read their configuration flags from after that name.
	var bypass []string
	if len(args) > 1 && args[0] == cli.DuringMaintenance {
		bypass, args = args[:1], args[1:]
	}
	switch args[0] {
	case "jobs":
		args, runtimeConfig, err = jobConfiguration(args, &output)
	case "down", "up", "maintenance:status":
		args, runtimeConfig, err = maintenanceConfiguration(args)
	}
	var invocation cli.Invocation
	if err == nil {
		invocation, err = s.catalog.registry.Parse(slices.Concat(bypass, args), &output)
	}
	if err != nil {
		destination := streams.Err
		if err == flag.ErrHelp {
			destination = streams.Out
		}
		if _, writeErr := io.Copy(destination, &output); writeErr != nil {
			return safeerror.Join("console output failed", err, writeErr)
		}
		return err
	}
	switch s.catalog.entries[invocation.Name()].requires {
	case databaseRuntime:
		return s.runSelected(ctx, invocation, streams)
	case jobsRuntime:
		return s.runJobs(ctx, runtimeConfig, invocation, streams)
	case maintenanceRuntime:
		return s.runMaintenance(ctx, runtimeConfig, invocation, streams)
	default:
		return invocation.Run(ctx, nil, streams)
	}
}

func hasConfigurationFlags(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--config", "-config", "--env-file", "-env-file":
			return true
		}
	}
	return false
}

func (c *Console[S]) inputPath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(c.root, path)
}

func (c *Console[S]) headless(settings S) S {
	if c.app.Headless == nil {
		return settings
	}
	return c.app.Headless(settings)
}

// logged makes a command log to standard error, so that standard output holds
// only the command's answer. Times are in the application's time zone; Build
// refuses a zone that does not exist, and until then the log uses UTC.
func (c *Console[S]) logged(settings S, streams cli.Streams) application.Option {
	zone, _ := c.app.Framework(&settings).TimeZone.Location()
	return application.WithLogger(logging.JSON(streams.Err, logging.Options{Location: zone}))
}

func (c *Console[S]) kernelSettings(settings S, kind foundation.KernelKind) (S, error) {
	if c.app.Kernel == nil {
		return settings, nil
	}
	return c.app.Kernel(settings, kind)
}

func (c *Console[S]) build(ctx context.Context, settings S, options ...application.Option) (*application.App, error) {
	builder, err := c.app.Compose(settings, options...)
	if err != nil {
		return nil, err
	}
	return builder.Build(ctx)
}

func (s *session[S]) load(a configArgs) (S, []config.Entry, error) {
	return s.loadWith(a, nil, nil)
}

func (s *session[S]) loadWith(a configArgs, environment config.Lookup, overrides []config.Override[S]) (S, []config.Entry, error) {
	if a == (configArgs{}) {
		a = s.defaults
	}
	return s.console.app.Load(Load[S]{TOMLFile: s.console.inputPath(a.Config), EnvFile: s.console.inputPath(a.EnvFile), Environment: environment, Overrides: overrides})
}

// loadBackground loads the settings of a process without a web server.
func (s *session[S]) loadBackground(a configArgs, publisher bool) (S, error) {
	app := s.console.app
	var overrides []config.Override[S]
	if app.Background != nil {
		overrides = app.Background(publisher)
	}
	settings, _, err := s.loadWith(a, nil, overrides)
	if err != nil {
		return settings, err
	}
	framework := app.Framework(&settings)
	framework.HTTP.Enabled, framework.Realtime.Enabled, framework.Realtime.Shared = false, false, false
	if !publisher {
		framework.Realtime.Publisher = false
	}
	return s.console.headless(settings), nil
}

func (s *session[S]) runCLI(ctx context.Context, builder *application.Builder, invocation cli.Invocation, streams cli.Streams, requires ...foundation.ProviderID) error {
	name := s.console.app.Name
	key := foundation.NewKey[*cli.Registry](string(name))
	builder.Register(cli.Module(name, key, s.catalog.registry, invocation, streams, requires...))
	app, err := builder.Build(ctx)
	if err != nil {
		return err
	}
	return app.Run(ctx, foundation.CLI)
}
