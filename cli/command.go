// Package cli declares typed commands, parses invocations before service startup
// and runs them through Foundry's shared application lifecycle. It never changes
// process globals, installs tools or calls os.Exit.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// Name identifies a CLI command.
type Name string

// MaxCommands is the most declarations one registry holds; New refuses more.
const MaxCommands = 1024

// MaxArguments is the most arguments one parse accepts, including the command name and a leading DuringMaintenance
// or CheckStart when Registry.Parse receives them; more is a usage error.
const MaxArguments = 256

// MaxArgumentBytes caps the combined length of all arguments of one parse, not of each argument; more is a
// usage error.
const MaxArgumentBytes = 1 << 20

// DuringMaintenance is the explicit operator flag, placed before the command
// name, that runs one invocation while application maintenance is paused.
// Draining (shutdown) still rejects every invocation.
const DuringMaintenance = "--during-maintenance"

// CheckStart is the explicit operator flag, placed before the command name,
// that asks whether a service command can start. The command loads its
// configuration and builds its application, then ends where the application
// would start: no provider boots, so nothing connects, listens or runs. The
// invocation writes one JSON line to Out, {"can_start":true} or
// {"can_start":false,"error":"...","diagnostic":{...}}, and fails when the
// answer is no. It never shows the text of an application error: "error" is then
// absent, or the framework's text around it.
// What the command writes to its own output goes to Err. Only a command
// declared with AllowCheckStart accepts the flag.
const CheckStart = "--check-start"

// Decoder performs pure argument parsing. It must return an owned value and
// leave resource acquisition to the command handler. Help returns flag.ErrHelp.
type Decoder[A any] func([]string, io.Writer) (A, error)

// Handler handles decoded command arguments using explicit streams.
type Handler[A any] func(context.Context, A, Streams) error

// Streams holds the command's input, output, and error streams.
type Streams struct {
	// In is the command's input. Confirm reads the answer from it, and refuses without reading an *os.File that is not a character device.
	In io.Reader
	// Out is the command's output stream. In, Out and Err must all be non-nil.
	Out io.Writer
	// Err is the command's diagnostic stream; Confirm writes its prompt to it.
	Err io.Writer
}

// Validate checks that all three streams are supplied.
func (s Streams) Validate() error {
	if s.In == nil || s.Out == nil || s.Err == nil {
		return safeerror.NewFault(fault.Invalid, "CLI requires explicit input, output and error streams")
	}
	return nil
}

// Description describes a command's name, summary, arguments, and the operator flags it accepts.
type Description struct {
	// Name is what the operator types: segments of lower-case letters, digits, "_", "." and "-", each starting
	// with a letter or digit, joined by ":", at most 128 bytes in total.
	Name Name `json:"name"`
	// Summary is the line that help prints beside the name: at most 4096 bytes, no control characters, may be empty.
	Summary string `json:"summary"`
	// Arguments is the Go type name of the decoded argument value, such as "main.Greeting". Define fills it;
	// it is not a usage line.
	Arguments string `json:"arguments"`
	// Maintenance reports that the command runs while maintenance is paused.
	Maintenance bool `json:"maintenance,omitempty"`
	// CheckStart reports that the command accepts the CheckStart flag.
	CheckStart bool `json:"check_start,omitempty"`
}

// Command pairs a command description with its typed argument decoder.
type Command[A any] struct {
	description Description
	decode      Decoder[A]
}

// Define keeps the concrete argument type through parsing and handler binding.
// Names are semantic identifiers; subcommands may use a typed custom decoder.
func Define[A any](name Name, summary string, decode Decoder[A]) Command[A] {
	return Command[A]{description: Description{Name: name, Summary: summary, Arguments: reflect.TypeFor[A]().String()}, decode: decode}
}

// Name returns the command name.
func (c Command[A]) Name() Name { return c.description.Name }

// AllowDuringMaintenance declares an operational command, such as a migration
// or the maintenance toggles themselves, that runs while maintenance is paused.
// Draining (shutdown) still rejects it. Other commands require the explicit
// DuringMaintenance flag for one invocation.
func (c Command[A]) AllowDuringMaintenance() Command[A] {
	c.description.Maintenance = true
	return c
}

// AllowCheckStart declares a service command, so that CheckStart can ask whether
// it starts. The check runs the handler until it starts its application with
// Run, RunKernels or Start of foundation.App, which then return an error. The
// handler must pass on the context it received and leave nothing behind before
// that call. A handler that serves in another way, or with another context,
// would really serve.
//
// Example: cli.Define("serve", "Run the HTTP application", serveFlags).AllowCheckStart()
func (c Command[A]) AllowCheckStart() Command[A] {
	c.description.CheckStart = true
	return c
}

func validName(name Name) bool {
	if len(name) == 0 || len(name) > identifier.MaxSemanticBytes {
		return false
	}
	for _, segment := range strings.Split(string(name), ":") {
		if !identifier.Semantic(segment) {
			return false
		}
	}
	return true
}

// Validate checks the command name, summary, and decoder.
func (c Command[A]) Validate() error {
	if !validName(c.Name()) || len(c.description.Summary) > 4096 || !utf8.ValidString(c.description.Summary) || strings.IndexFunc(c.description.Summary, unicode.IsControl) >= 0 || c.decode == nil {
		return safeerror.NewFault(fault.Invalid, "command requires a semantic name, single-line summary and typed decoder")
	}
	return nil
}

// Declaration is the heterogeneous registration boundary. Factories resolve
// concrete services only for the selected command, after application startup.
// Plugins can export declarations for explicit inclusion in the same registry.
type Declaration struct {
	description Description
	parse       func([]string, io.Writer) (func(context.Context, foundation.Resolver, Streams) error, error)
}

// Declare binds the command to a typed handler constructor after validating both.
func (c Command[A]) Declare(construct func(foundation.Resolver) (Handler[A], error)) (Declaration, error) {
	if err := c.Validate(); err != nil {
		return Declaration{}, err
	}
	if construct == nil {
		return Declaration{}, safeerror.NewFault(fault.Invalid, "command requires a typed handler constructor")
	}
	return Declaration{description: c.description, parse: func(args []string, help io.Writer) (func(context.Context, foundation.Resolver, Streams) error, error) {
		input, err := c.decode(args, help)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, resolver foundation.Resolver, streams Streams) error {
			handler, err := construct(resolver)
			if err != nil {
				return err
			}
			if handler == nil {
				return safeerror.NewFault(fault.Invalid, "command constructor returned a nil handler")
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return handler(ctx, input, streams)
		}, nil
	}}, nil
}

// Format writes a fixed label without exposing the declaration.
func (Declaration) Format(state fmt.State, _ rune) { _, _ = state.Write([]byte("CLI declaration")) }

// Registry freezes explicit declarations. New, Describe and Parse perform no
// service construction, kernel startup or external I/O beyond the help writer.
type Registry struct{ entries map[Name]Declaration }

// New constructs a command registry, rejecting invalid, duplicate, or excessive declarations.
func New(declarations ...Declaration) (*Registry, error) {
	if len(declarations) > MaxCommands {
		return nil, safeerror.NewFault(fault.Invalid, "too many CLI commands")
	}
	r := &Registry{entries: make(map[Name]Declaration, len(declarations))}
	for _, d := range declarations {
		if d.parse == nil || !validName(d.description.Name) {
			return nil, safeerror.NewFault(fault.Invalid, "invalid CLI declaration")
		}
		if _, exists := r.entries[d.description.Name]; exists {
			return nil, safeerror.NewFault(fault.Duplicate, "duplicate CLI command")
		}
		r.entries[d.description.Name] = d
	}
	return r, nil
}

// Describe returns command descriptions sorted by name; a nil registry returns nil.
func (r *Registry) Describe() []Description {
	if r == nil {
		return nil
	}
	result := make([]Description, 0, len(r.entries))
	for _, d := range r.entries {
		result = append(result, d.description)
	}
	slices.SortFunc(result, func(a, b Description) int { return strings.Compare(string(a.Name), string(b.Name)) })
	return result
}

func validateArguments(args []string) error {
	if len(args) > MaxArguments {
		return ownedUsage("too many command arguments")
	}
	size := 0
	for _, arg := range args {
		if len(arg) > MaxArgumentBytes-size || !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return ownedUsage("command arguments exceed their bounds or contain invalid text")
		}
		size += len(arg)
	}
	return nil
}

// Parse parses command arguments without constructing the handler. Help requests write help and
// return flag.ErrHelp.
func (r *Registry) Parse(args []string, help io.Writer) (Invocation, error) {
	if r == nil || r.entries == nil || help == nil {
		return Invocation{}, safeerror.NewFault(fault.Invalid, "CLI parsing requires a registry and help writer")
	}
	if err := validateArguments(args); err != nil {
		return Invocation{}, err
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		var writeErr error
		if err := callback.Isolated("write CLI help", func() error {
			for _, description := range r.Describe() {
				if _, err := fmt.Fprintf(help, "%s\t%s\n", description.Name, description.Summary); err != nil {
					writeErr = err
					break
				}
			}
			return nil
		}); err != nil {
			return Invocation{}, err
		}
		if writeErr != nil {
			return Invocation{}, writeErr
		}
		return Invocation{}, flag.ErrHelp
	}
	bypass := len(args) > 0 && args[0] == DuringMaintenance
	check := len(args) > 0 && args[0] == CheckStart
	if bypass || check {
		args = args[1:]
	}
	if len(args) == 0 {
		return Invocation{}, ownedUsage("expected a command; use --help")
	}
	d, ok := r.entries[Name(args[0])]
	if !ok {
		return Invocation{}, ownedUsage("unknown command; use --help")
	}
	if check && !d.description.CheckStart {
		return Invocation{}, ownedUsage("this command does not support " + CheckStart)
	}
	var invoke func(context.Context, foundation.Resolver, Streams) error
	var parseErr error
	err := callback.Isolated("parse CLI arguments", func() error { invoke, parseErr = d.parse(slices.Clone(args[1:]), help); return nil })
	if err != nil {
		return Invocation{}, err
	}
	if parseErr != nil {
		return Invocation{}, parseErr
	}
	if invoke == nil {
		return Invocation{}, safeerror.NewFault(fault.Internal, "command parser returned no invocation")
	}
	return Invocation{state: &invocation{registry: r, name: d.description.Name, maintenance: bypass || d.description.Maintenance, check: check, run: invoke}}, nil
}

type invocation struct {
	registry    *Registry
	name        Name
	maintenance bool
	check       bool
	claimed     atomic.Bool
	run         func(context.Context, foundation.Resolver, Streams) error
}

// Invocation owns one parsed command. Copies share its execution claim: an
// invocation runs at most once, including on failure, avoiding accidental retry
// of a partially completed mutation. Parse again for an intentional new run.
type Invocation struct{ state *invocation }

// Name returns the parsed command name, or an empty name for a zero invocation.
func (i Invocation) Name() Name {
	if i.state == nil {
		return ""
	}
	return i.state.name
}

// Format writes a fixed label without exposing parsed arguments.
func (Invocation) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("parsed CLI invocation"))
}

// Run runs the invocation at most once after validating context and streams, with maintenance
// admission and callback isolation. An invocation parsed with CheckStart starts nothing.
func (i Invocation) Run(ctx context.Context, resolver foundation.Resolver, streams Streams) error {
	if i.state == nil || i.state.run == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "uninitialized CLI invocation or context")
	}
	if err := streams.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !i.state.claimed.CompareAndSwap(false, true) {
		return safeerror.NewFault(fault.Closed, "CLI invocation already ran")
	}
	return observability.Observe(ctx, observability.Operation{Kind: observability.CLI, Name: observability.Name(strings.ReplaceAll(string(i.Name()), ":", "."))}, func(ctx context.Context) error {
		gate := maintenance.FromContext(ctx)
		if gate == nil {
			// Manual compositions may attach only an observation recorder.
			gate = observability.FromContext(ctx).Gate()
		}
		if err := gate.Admit(); err != nil && (!i.state.maintenance || err != maintenance.ErrMaintenance) {
			return err
		}
		run := func(ctx context.Context, streams Streams) error {
			var outcome error
			if err := callback.Isolated("run CLI command", func() error { outcome = i.state.run(ctx, resolver, streams); return nil }); err != nil {
				return err
			}
			if outcome != nil {
				return outcome
			}
			return ctx.Err()
		}
		if i.state.check {
			return checkStart(ctx, streams, run)
		}
		return run(ctx, streams)
	})
}
