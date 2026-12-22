package console

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/devserver"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type devArgs struct {
	configArgs
	PortBase uint
}

func devFlags() cli.Decoder[devArgs] {
	return cli.Flags(func(f *flag.FlagSet, a *devArgs) {
		addConfigurationFlags(f, &a.configArgs)
		f.UintVar(&a.PortBase, "port-base", 0, "first portal's dev server port, the others following in name order (default: the configured port base)")
	}, func(a devArgs) error {
		if a.PortBase != 0 && (a.PortBase < 1024 || a.PortBase > 65535) {
			return clidiag.Usage("--port-base must be a port from 1024 to 65535")
		}
		return nil
	})
}

// setVariable returns env with name set, replacing an earlier value.
func setVariable(env []string, name string, port uint) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		existing, _, _ := strings.Cut(entry, "=")
		return existing == name
	})
	return append(env, name+"="+strconv.FormatUint(uint64(port), 10))
}

func devLookup(env []string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		for _, entry := range env {
			if name, value, _ := strings.Cut(entry, "="); name == key {
				return value, true
			}
		}
		return os.LookupEnv(key)
	}
}

// devConfiguration loads the settings dev runs with and returns them with the
// development processes and the server environment.
func (s *session[S]) devConfiguration(a devArgs, initial Development) (S, Development, []string, error) {
	var zero S
	env := slices.Clone(initial.Environment)
	if a.PortBase != 0 {
		if initial.PortVariable == "" {
			return zero, Development{}, nil, safeerror.NewFault(fault.Invalid, "--port-base requires console Development.PortVariable")
		}
		env = setVariable(env, initial.PortVariable, a.PortBase)
	}
	settings, _, err := s.loadWith(a.configArgs, devLookup(env), nil)
	if err != nil {
		return zero, Development{}, nil, err
	}
	development, err := s.console.app.Development(settings)
	if err != nil {
		return zero, Development{}, nil, err
	}
	if initial.PortVariable != "" && development.PortBase != 0 {
		env = setVariable(env, initial.PortVariable, uint(development.PortBase))
	}
	return settings, development, env, nil
}

func (s *session[S]) dev(parent context.Context, a devArgs, streams cli.Streams) error {
	initial, err := s.console.app.Development(s.console.app.Defaults())
	if err != nil {
		return err
	}
	for _, tool := range initial.Toolchain {
		if info, err := os.Stat(s.console.inputPath(filepath.FromSlash(tool.Directory))); err != nil || !info.IsDir() {
			return safeerror.NewFault(fault.Missing, tool.Missing)
		}
	}
	settings, development, env, err := s.devConfiguration(a, initial)
	if err != nil {
		return err
	}
	if err := s.checkGraph(parent, settings); err != nil {
		return err
	}

	options := devserver.Options{
		Root:    s.console.root,
		Target:  "./cmd/artisan",
		Args:    []string{"serve"},
		Env:     env,
		Watched: slices.Clone(development.Watched),
	}
	var files []string
	for _, input := range [][2]string{{"--config", a.Config}, {"--env-file", a.EnvFile}} {
		if input[1] != "" {
			files = append(files, input[0], s.console.inputPath(input[1]))
			options.Watched = append(options.Watched, s.console.inputPath(input[1]))
		}
	}
	options.Args = append(options.Args, files...)
	if development.Check != nil {
		options.OnChange = func() error { return development.Check(s.console.root) }
	}
	for _, command := range development.Commands {
		command.Args = append(slices.Clone(command.Args), files...)
		options.Commands = append(options.Commands, command)
	}
	options.Helpers = append(options.Helpers, development.Helpers...)

	return s.console.supervise(parent, options, streams)
}
