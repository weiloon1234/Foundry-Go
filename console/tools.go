package console

import (
	"context"
	"encoding/json"
	"flag"
	"go/ast"
	"go/token"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// scaffoldKinds names the kinds of the pinned tool's make command. Application
// binaries do not link the generator; a test holds this list equal to its own.
var scaffoldKinds = []string{"model", "dto", "endpoint", "enum", "job", "command", "event", "listener", "policy", "middleware", "rule", "notification", "migration", "seeder"}

type doctorArgs struct {
	Gopls        string
	RequireGopls bool
}

type testArgs struct {
	Run     string
	Count   int
	Timeout time.Duration
}

type scaffoldArgs struct {
	Name, Dir, ID, Table, Queue, Origin, Version    string
	Create, Method, Path, Cases, Event              string
	Subject, Resource, HTTP, Role                   string
	Translated, Attachment, Attachments, Meta, Disk string
	Access, Actor                                   string
}

type relationArgs struct{ Name, Dir, BelongsTo, HasMany, Key string }

// scaffoldFlag is one kind-specific flag. required flags are always passed to
// the tool, which validates them; the others only when given.
type scaffoldFlag struct {
	name, fallback, usage string
	required              bool
	value                 func(*scaffoldArgs) *string
}

func scaffoldOptions(kind string) []scaffoldFlag {
	var result []scaffoldFlag
	if kind != "model" && kind != "dto" && kind != "enum" {
		result = append(result, scaffoldFlag{"id", "", "stable semantic declaration ID", true, func(a *scaffoldArgs) *string { return &a.ID }})
	}
	switch kind {
	case "model":
		result = append(result,
			scaffoldFlag{"table", "", "explicit persisted table name", true, func(a *scaffoldArgs) *string { return &a.Table }},
			scaffoldFlag{"translated", "", "comma-separated translations.Text slot field names", false, func(a *scaffoldArgs) *string { return &a.Translated }},
			scaffoldFlag{"attachment", "", "comma-separated attachments.One slot field names", false, func(a *scaffoldArgs) *string { return &a.Attachment }},
			scaffoldFlag{"attachments", "", "comma-separated attachments.Many slot field names", false, func(a *scaffoldArgs) *string { return &a.Attachments }},
			scaffoldFlag{"metadata", "", "comma-separated metadata.Value slot field names, each with a new DTO", false, func(a *scaffoldArgs) *string { return &a.Meta }},
			scaffoldFlag{"disk", "", "storage disk ID of the attachment slots", false, func(a *scaffoldArgs) *string { return &a.Disk }})
	case "dto":
		result = append(result,
			scaffoldFlag{"http", "", "HTTP helper: body, response, both or error (default: no helper)", false, func(a *scaffoldArgs) *string { return &a.HTTP }},
			scaffoldFlag{"role", "", "DTO role: response (no request validation) or row (datatable row bindings) (default: request validation)", false, func(a *scaffoldArgs) *string { return &a.Role }})
	case "job":
		result = append(result, scaffoldFlag{"queue", "default", "typed job routing queue", true, func(a *scaffoldArgs) *string { return &a.Queue }})
	case "migration":
		result = append(result,
			scaffoldFlag{"origin", "", "migration owner", true, func(a *scaffoldArgs) *string { return &a.Origin }},
			scaffoldFlag{"version", "", "introducing application release", true, func(a *scaffoldArgs) *string { return &a.Version }},
			scaffoldFlag{"create", "", "start from a CREATE TABLE statement for this table", false, func(a *scaffoldArgs) *string { return &a.Create }})
	case "endpoint":
		result = append(result,
			scaffoldFlag{"method", "POST", "HTTP method: GET, POST, PUT, PATCH or DELETE", true, func(a *scaffoldArgs) *string { return &a.Method }},
			scaffoldFlag{"path", "", "static route path, such as /notes", true, func(a *scaffoldArgs) *string { return &a.Path }},
			scaffoldFlag{"access", "", "public (default) or guarded", false, func(a *scaffoldArgs) *string { return &a.Access }},
			scaffoldFlag{"actor", "", "actor model of a guarded endpoint: a type of this package, or import/path.Type", false, func(a *scaffoldArgs) *string { return &a.Actor }})
	case "enum":
		result = append(result, scaffoldFlag{"cases", "", "comma-separated lower_snake_case values", false, func(a *scaffoldArgs) *string { return &a.Cases }})
	case "listener":
		result = append(result, scaffoldFlag{"event", "", "exported event payload type of this package", false, func(a *scaffoldArgs) *string { return &a.Event }})
	case "policy":
		result = append(result,
			scaffoldFlag{"subject", "", "exported authenticated model type of this package", false, func(a *scaffoldArgs) *string { return &a.Subject }},
			scaffoldFlag{"resource", "", "exported resource type of this package", false, func(a *scaffoldArgs) *string { return &a.Resource }})
	}
	return result
}

func (s *session[S]) toolCommands() []entry {
	entries := []entry{
		command("doctor", "Inspect the pinned framework and installed tools", developmentTools, doctorFlags(), s.doctor),
		command("generate", "Generate typed declarations with the pinned tool", developmentTools, emptyFlags(), s.generate(false)),
		command("generate:check", "Check generated output without rewriting it", developmentTools, emptyFlags(), s.generate(true)),
		command("make:request", "Scaffold an HTTP request DTO in an existing package", developmentTools, scaffoldDecoder("dto", nil), s.scaffold("dto", nil, "--http", "body")),
		command("make:response", "Scaffold an HTTP response DTO in an existing package", developmentTools, scaffoldDecoder("dto", nil), s.scaffold("dto", nil, "--role", "response", "--http", "response")),
		command("make:relation", "Add a belongs-to or has-many relation to a model", developmentTools, relationDecoder, s.relation),
		command("test", "Run the application test suite", developmentTools, testFlags(), s.test(false)),
		command("test:race", "Run application tests with race detection", developmentTools, testFlags(), s.test(true)),
	}
	for _, kind := range scaffoldKinds {
		article := "a "
		if strings.HasPrefix(kind, "e") {
			article = "an "
		}
		options := scaffoldOptions(kind)
		entries = append(entries, command(cli.Name("make:"+kind), "Scaffold "+article+kind+" in an existing package", developmentTools, scaffoldDecoder(kind, options), s.scaffold(kind, options)))
	}
	return entries
}

func doctorFlags() cli.Decoder[doctorArgs] {
	return cli.Flags(func(f *flag.FlagSet, a *doctorArgs) {
		f.StringVar(&a.Gopls, "gopls", "gopls", "installed gopls executable")
		f.BoolVar(&a.RequireGopls, "require-gopls", false, "require an available gopls")
	}, nil)
}

func testFlags() cli.Decoder[testArgs] {
	return cli.Flags(func(f *flag.FlagSet, a *testArgs) {
		f.StringVar(&a.Run, "run", "", "test-name regular expression")
		f.IntVar(&a.Count, "count", 1, "test repetitions")
		f.DurationVar(&a.Timeout, "timeout", 5*time.Minute, "per-package test timeout")
	}, func(a testArgs) error {
		if a.Count < 1 || a.Timeout <= 0 {
			return clidiag.Usage("--count and --timeout must be positive")
		}
		return nil
	})
}

func scaffoldDecoder(kind string, options []scaffoldFlag) cli.Decoder[scaffoldArgs] {
	return func(args []string, help io.Writer) (scaffoldArgs, error) {
		var a scaffoldArgs
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			a.Name, args = args[0], args[1:]
		}
		f := flag.NewFlagSet("make:"+kind, flag.ContinueOnError)
		f.SetOutput(help)
		f.StringVar(&a.Dir, "dir", "", "existing project package (required)")
		var named string
		f.StringVar(&named, "name", "", "exported declaration name (or use a positional name)")
		for _, option := range options {
			f.StringVar(option.value(&a), option.name, option.fallback, option.usage)
		}
		if err := cli.ParseFlags(f, args); err != nil {
			return scaffoldArgs{}, err
		}
		if f.NArg() == 1 && a.Name == "" {
			a.Name = f.Arg(0)
		} else if f.NArg() != 0 {
			return scaffoldArgs{}, clidiag.Usage("scaffolding accepts one declaration name")
		}
		if named != "" {
			if a.Name != "" {
				return scaffoldArgs{}, clidiag.Usage("use a positional name or --name, not both")
			}
			a.Name = named
		}
		if a.Dir == "" || len(a.Name) > 128 || !token.IsIdentifier(a.Name) || !ast.IsExported(a.Name) {
			return scaffoldArgs{}, clidiag.Usage("scaffolding requires --dir and an exported Go declaration name")
		}
		return a, nil
	}
}

// relationDecoder checks the shape of the command; the tool checks the models.
func relationDecoder(args []string, help io.Writer) (relationArgs, error) {
	var a relationArgs
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		a.Name, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("make:relation", flag.ContinueOnError)
	f.SetOutput(help)
	f.StringVar(&a.Dir, "dir", "", "existing project package (required)")
	var named string
	f.StringVar(&named, "name", "", "relation as Model.Field (or use a positional name)")
	f.StringVar(&a.BelongsTo, "belongs-to", "", "related model holding the referenced primary key")
	f.StringVar(&a.HasMany, "has-many", "", "related model holding the foreign key")
	f.StringVar(&a.Key, "key", "", "foreign-key field: on this model for --belongs-to, on the related model for --has-many")
	if err := cli.ParseFlags(f, args); err != nil {
		return relationArgs{}, err
	}
	if f.NArg() == 1 && a.Name == "" {
		a.Name = f.Arg(0)
	} else if f.NArg() != 0 {
		return relationArgs{}, clidiag.Usage("scaffolding accepts one declaration name")
	}
	if named != "" {
		if a.Name != "" {
			return relationArgs{}, clidiag.Usage("use a positional name or --name, not both")
		}
		a.Name = named
	}
	model, field, _ := strings.Cut(a.Name, ".")
	if a.Dir == "" || a.Key == "" || (a.BelongsTo == "") == (a.HasMany == "") || len(a.Name) > 256 || !token.IsIdentifier(model) || !token.IsIdentifier(field) {
		return relationArgs{}, clidiag.Usage("make:relation requires Model.Field, --dir, --key and one of --belongs-to or --has-many")
	}
	return a, nil
}

func success(output io.Writer) error {
	return json.NewEncoder(output).Encode(struct {
		OK bool `json:"ok"`
	}{true})
}

func (s *session[S]) doctor(ctx context.Context, a doctorArgs, streams cli.Streams) error {
	args := []string{"tool", "foundry", "doctor", "--dir", ".", "--format", "json", "--gopls", a.Gopls}
	if a.RequireGopls {
		args = append(args, "--require-gopls")
	}
	return s.console.child(ctx, s.console.root, "go", args, streams)
}

func (s *session[S]) generate(check bool) cli.Handler[noArgs] {
	return func(ctx context.Context, _ noArgs, streams cli.Streams) error {
		args := []string{"tool", "foundry", "generate", "--recursive", "--dir", "."}
		if check {
			args = append(args, "--check")
		}
		return s.development(ctx, args, streams)
	}
}

func (s *session[S]) test(race bool) cli.Handler[testArgs] {
	return func(ctx context.Context, a testArgs, streams cli.Streams) error {
		args := []string{"test"}
		if race {
			args = append(args, "-race")
		}
		args = append(args, "-run", a.Run, "-count", strconv.Itoa(a.Count), "-timeout", a.Timeout.String(), "./...")
		return s.development(ctx, args, streams)
	}
}

func (s *session[S]) development(ctx context.Context, args []string, streams cli.Streams) error {
	// why: tool progress goes to stderr so that successful stdout stays one JSON value.
	if err := s.console.child(ctx, s.console.root, "go", args, cli.Streams{In: streams.In, Out: streams.Err, Err: streams.Err}); err != nil {
		return err
	}
	return success(streams.Out)
}

// scaffold runs the pinned tool's make for kind. fixed are the arguments the
// command always passes. A DTO with an HTTP helper is generated immediately.
func (s *session[S]) scaffold(kind string, options []scaffoldFlag, fixed ...string) cli.Handler[scaffoldArgs] {
	return func(ctx context.Context, a scaffoldArgs, streams cli.Streams) error {
		dir, err := s.console.packageDirectory(a.Dir)
		if err != nil {
			return err
		}
		args := []string{"tool", "foundry", "make", kind, a.Name, "--dir", dir}
		for _, option := range options {
			if value := *option.value(&a); option.required || value != "" {
				args = append(args, "--"+option.name, value)
			}
		}
		args = append(args, fixed...)
		if err := s.development(ctx, args, cli.Streams{In: streams.In, Out: io.Discard, Err: streams.Err}); err != nil {
			return err
		}
		if len(fixed) != 0 || a.HTTP != "" {
			if err := s.generate(false)(ctx, noArgs{}, streams); err != nil {
				return safeerror.Prefix("scaffold "+a.Name+" was created but generation failed; fix the error and run generate", err)
			}
			return nil
		}
		return success(streams.Out)
	}
}

func (s *session[S]) relation(ctx context.Context, a relationArgs, streams cli.Streams) error {
	dir, err := s.console.packageDirectory(a.Dir)
	if err != nil {
		return err
	}
	side, related := "--belongs-to", a.BelongsTo
	if a.HasMany != "" {
		side, related = "--has-many", a.HasMany
	}
	return s.development(ctx, []string{"tool", "foundry", "make", "relation", a.Name, "--dir", dir, side, related, "--key", a.Key}, streams)
}

func (c *Console[S]) packageDirectory(path string) (string, error) {
	abs := c.inputPath(path)
	rel, err := filepath.Rel(c.root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", clidiag.Usage("scaffold directory must be inside this project")
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || resolved != filepath.Clean(abs) {
		return "", clidiag.Usage("scaffold directory must exist without symlink traversal")
	}
	return resolved, nil
}
