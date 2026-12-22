package console

import (
	"context"
	"flag"
	"io"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Command is one application command for a console of settings type S. Declare
// it with Standalone, Configured or Database. Its zero value is refused.
type Command[S any] struct {
	build func(*session[S]) entry
}

// Arguments declares the typed arguments of a command to which the console adds
// its own flags, with the meaning of cli.FlagsWithArgs. Every field is optional.
// The console's flags cannot be declared again.
//
// Example: console.Arguments[createUserArgs]{Flags: userFlags, Validate: validateUser}
type Arguments[A any] struct {
	// Flags binds the command's flags to a fresh A.
	Flags func(*flag.FlagSet, *A)
	// Positional binds the arguments remaining after flags. Nil refuses them.
	Positional func(*A, []string) error
	// Validate checks the parsed arguments; an error is a usage error.
	Validate func(A) error
}

// Standalone declares a command that needs no configuration and no service.
//
// Example: console.Standalone[config.Settings]("mail:preview", "Render a mail fixture", previewArgs, preview)
func Standalone[S, A any](name cli.Name, summary string, decode cli.Decoder[A], run cli.Handler[A]) Command[S] {
	return Command[S]{build: func(*session[S]) entry { return command(name, summary, noServices, decode, run) }}
}

// Configured declares a command that receives the loaded settings. The console
// adds --config and --env-file and loads after the arguments are accepted. It
// builds nothing and does not apply Application.Headless to the settings.
//
// Example: console.Configured("sitemap:write", "Write the sitemap", console.Arguments[sitemapArgs]{Flags: sitemapFlags}, writeSitemap)
func Configured[S, A any](name cli.Name, summary string, arguments Arguments[A], run func(context.Context, S, A, cli.Streams) error) Command[S] {
	return Command[S]{build: func(s *session[S]) entry {
		var files configArgs
		decode := arguments.decoder(func(f *flag.FlagSet) {
			files = configArgs{}
			addConfigurationFlags(f, &files)
		}, nil)
		var handler cli.Handler[A]
		if run != nil {
			handler = func(ctx context.Context, a A, streams cli.Streams) error {
				settings, _, err := s.load(files)
				if err != nil {
					return err
				}
				return run(ctx, settings, a, streams)
			}
		}
		e := command(name, summary, settingsOnly, decode, handler)
		if e.err == nil {
			e.err = arguments.check(func(f *flag.FlagSet) { addConfigurationFlags(f, &configArgs{}) })
		}
		return e
	}}
}

// decoder parses the console's flags and the command's arguments from one flag
// set. framework binds the console's flags; required runs after the command's
// own validation.
func (a Arguments[A]) decoder(framework func(*flag.FlagSet), required func() error) cli.Decoder[A] {
	configure := func(f *flag.FlagSet, value *A) {
		framework(f)
		if a.Flags != nil {
			a.Flags(f, value)
		}
	}
	validate := func(value A) error {
		if a.Validate != nil {
			if err := a.Validate(value); err != nil {
				return err
			}
		}
		if required != nil {
			return required()
		}
		return nil
	}
	return cli.FlagsWithArgs(configure, a.Positional, validate)
}

// check refuses, at registration, a flag declared twice or one the console adds.
func (a Arguments[A]) check(framework func(*flag.FlagSet)) (err error) {
	if a.Flags == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			err = safeerror.NewFault(fault.Invalid, "declares a flag the console already adds, or declares one twice")
		}
	}()
	flags := flag.NewFlagSet("command", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	framework(flags)
	var value A
	a.Flags(flags, &value)
	return nil
}

type noArgs struct{}

type configArgs struct{ Config, EnvFile string }

func emptyFlags() cli.Decoder[noArgs] {
	return cli.Flags(func(*flag.FlagSet, *noArgs) {}, nil)
}

func configurationFlags() cli.Decoder[configArgs] {
	return cli.Flags(addConfigurationFlags, nil)
}

func addConfigurationFlags(f *flag.FlagSet, a *configArgs) {
	f.StringVar(&a.Config, "config", "", "explicit TOML file")
	f.StringVar(&a.EnvFile, "env-file", "", "explicit local environment file")
}
