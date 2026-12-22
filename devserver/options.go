package devserver

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Default timing intervals for filesystem monitoring and child process lifecycle.
const (
	// DefaultPollInterval is how often the watched files are checked for changes when Options.PollInterval is zero or
	// negative.
	DefaultPollInterval = 500 * time.Millisecond
	// DefaultSettleInterval is how long the watched files must stay unchanged after a change before the loop reacts, used
	// when Options.SettleInterval is zero or negative.
	DefaultSettleInterval = 200 * time.Millisecond
	// DefaultWaitDelay is how long a child process or go build that the loop stops on Unix has to exit after SIGTERM before
	// it is killed. Options has no field to change it.
	DefaultWaitDelay = 5 * time.Second
)

// Helper specifies a persistent auxiliary background process to supervise,
// such as a frontend Vite portal dev server.
type Helper struct {
	// Name identifies the helper process and prefixes its output lines (e.g. "admin" -> "[admin] ").
	Name string

	// Executable is the binary or script to run (e.g. "npm").
	Executable string

	// Args contains command line arguments (e.g. ["--prefix", "web", "run", "dev", ...]).
	Args []string

	// Dir is the working directory for the command. If empty, defaults to Options.Root.
	Dir string

	// Env contains optional additional environment variables.
	Env []string

	// Banner is an optional startup announcement line printed once to the status
	// stream after the helpers are started, before the first build
	// (e.g. "admin: http://127.0.0.1:8080/ (Vite on 5173)").
	Banner string
}

// Command is one more process of the server binary, such as a queue worker. It
// gets the server's Env and is stopped, rebuilt and started together with it.
type Command struct {
	// Name prefixes the output lines of the process, for example "worker".
	Name string

	// Args contains the arguments passed to the server binary.
	Args []string

	// Banner is an optional announcement printed once before the first build.
	Banner string
}

// Options configures the development server supervision loop.
type Options struct {
	// Root is the project root directory. Required.
	Root string

	// Target is the Go package to build (default: "./cmd/artisan").
	Target string

	// Binary is the path where the built executable is placed. Relative paths
	// are resolved under Root.
	// Optional; defaults to filepath.Join(Root, "bin", "dev-server").
	Binary string

	// Args contains arguments passed to the server binary (e.g. ["serve", ...]).
	Args []string

	// Env contains environment variables added to the server child (e.g. ["WEB__ENABLED=true", ...]).
	Env []string

	// Watched contains additional file, directory, or glob paths to watch beyond the defaults.
	// Default watched paths include cmd/, internal/, root .go files, go.mod, and go.sum.
	// Glob patterns and relative paths are evaluated relative to Root and may
	// leave it. A directory named literally is watched even when it is a symlink
	// or has a name that is otherwise ignored (hidden, node_modules, testdata,
	// vendor).
	Watched []string

	// PollInterval is the polling frequency for filesystem changes (default: 500ms).
	PollInterval time.Duration

	// SettleInterval is the debounce duration after a detected change (default: 200ms).
	SettleInterval time.Duration

	// Helpers defines persistent child processes to run alongside the server
	// (e.g. Vite dev servers for frontend portals).
	// Each helper copies a generic Streams.In reader in a goroutine. A blocked
	// read keeps that goroutine until it returns. Pass a file or nil if the
	// reader can block indefinitely.
	// On Unix a helper cannot read the terminal: when Streams.In is a terminal
	// (a character device), the helper gets a pipe that carries nothing and
	// stays open until the helper exits.
	// A blocked output writer delays cleanup of the helper's process group.
	// Pass writers that do not block.
	Helpers []Helper

	// Commands defines further processes of the server binary to keep running
	// beside the server. Unlike a Helper, one that stops does not end the loop.
	Commands []Command

	// OnChange is an optional validation callback executed after a file change settles,
	// before rebuilding the server binary. If it returns an error or panics, the loop
	// halts cleanly and returns a safe framework error.
	OnChange func() error

	// StatusWriter optionally overrides where dev lifecycle status messages are written.
	// If nil, defaults to Streams.Err.
	StatusWriter io.Writer
}

// Validate verifies configuration options and returns a normalized, snapshotted copy.
func (o Options) Validate() (Options, error) {
	if o.Root == "" {
		return Options{}, safeerror.NewFault(fault.Invalid, "devserver requires a project root directory")
	}
	abs, err := filepath.Abs(o.Root)
	if err != nil {
		return Options{}, safeerror.WrapFault(fault.Invalid, "cannot resolve project directory", err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Options{}, safeerror.WrapFault(fault.Invalid, "project directory does not exist", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return Options{}, safeerror.NewFault(fault.Invalid, "project directory does not exist")
	}

	res := o
	res.Root = resolved
	if res.Target == "" {
		res.Target = "./cmd/artisan"
	}
	if res.Binary == "" {
		res.Binary = filepath.Join(res.Root, "bin", "dev-server")
	} else if !filepath.IsAbs(res.Binary) {
		res.Binary = filepath.Join(res.Root, res.Binary)
	}
	if res.PollInterval <= 0 {
		res.PollInterval = DefaultPollInterval
	}
	if res.SettleInterval <= 0 {
		res.SettleInterval = DefaultSettleInterval
	}
	res.Args = slices.Clone(o.Args)
	res.Env = slices.Clone(o.Env)
	res.Watched = slices.Clone(o.Watched)

	res.Commands = slices.Clone(o.Commands)
	for i, command := range o.Commands {
		if command.Name == "" || len(command.Args) == 0 {
			return Options{}, safeerror.NewFault(fault.Invalid, "command requires name and arguments")
		}
		res.Commands[i].Args = slices.Clone(command.Args)
	}
	if len(o.Helpers) > 0 {
		res.Helpers = make([]Helper, len(o.Helpers))
		for i, h := range o.Helpers {
			if h.Name == "" || h.Executable == "" {
				return Options{}, safeerror.NewFault(fault.Invalid, "helper requires name and executable")
			}
			clone := h
			clone.Args = slices.Clone(h.Args)
			clone.Env = slices.Clone(h.Env)
			res.Helpers[i] = clone
		}
	}
	return res, nil
}
