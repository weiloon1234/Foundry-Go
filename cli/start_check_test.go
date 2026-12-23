package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
)

// serviceCommand runs an application whose provider and kernel count their calls.
func serviceCommand(started *atomic.Int32, run cli.Handler[arguments]) cli.Declaration {
	if run == nil {
		run = func(ctx context.Context, _ arguments, streams cli.Streams) error {
			if _, err := io.WriteString(streams.Out, "loading\n"); err != nil {
				return err
			}
			app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(time.Second)).Register(foundation.Module{
				Name: "service",
				OnRegister: func(r *foundation.Registrar) error {
					return r.Kernel(foundation.Worker, func(*foundation.Runtime) (foundation.Kernel, error) {
						started.Add(1)
						return foundation.KernelFunc(func(context.Context) error { return nil }), nil
					})
				},
				OnBoot: func(context.Context, *foundation.Runtime) error { started.Add(1); return nil },
			}).Build(ctx)
			if err != nil {
				return err
			}
			return app.Run(ctx, foundation.Worker)
		}
	}
	declaration, err := command().AllowCheckStart().Declare(func(foundation.Resolver) (cli.Handler[arguments], error) { return run, nil })
	if err != nil {
		panic(err)
	}
	return declaration
}

func checkStart(t *testing.T, declaration cli.Declaration, out io.Writer) (string, error) {
	t.Helper()
	registry, err := cli.New(declaration)
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := registry.Parse([]string{cli.CheckStart, "greet", "--name", "Ada"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics strings.Builder
	err = invocation.Run(t.Context(), nil, cli.Streams{In: strings.NewReader(""), Out: out, Err: &diagnostics})
	return diagnostics.String(), err
}

func TestCheckStartBuildsTheApplicationAndStartsNothing(t *testing.T) {
	var started atomic.Int32
	declaration := serviceCommand(&started, nil)
	var out strings.Builder
	diagnostics, err := checkStart(t, declaration, &out)
	if err != nil || out.String() != "{\"can_start\":true}\n" || diagnostics != "loading\n" {
		t.Fatalf("start check = %q, %q, %v", out.String(), diagnostics, err)
	}
	if started.Load() != 0 {
		t.Fatal("a start check started the application")
	}
	registry, _ := cli.New(declaration)
	invocation, err := registry.Parse([]string{"greet", "--name", "Ada"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := invocation.Run(t.Context(), nil, streams(&out)); err != nil || out.String() != "loading\n" || started.Load() != 2 {
		t.Fatalf("the command itself = %q after %d starts, %v", out.String(), started.Load(), err)
	}
}

func TestCheckStartEndsWhereAHandlerStartsItsApplication(t *testing.T) {
	continued := false
	handler := func(ctx context.Context, _ arguments, _ cli.Streams) (err error) {
		app, err := foundation.NewBuilder().Build(ctx)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, app.Shutdown(ctx), errors.New("cleanup after a refused start")) }()
		if err := app.Start(ctx); err != nil {
			return err
		}
		continued = true
		return nil
	}
	var out strings.Builder
	if _, err := checkStart(t, serviceCommand(nil, handler), &out); err != nil || out.String() != "{\"can_start\":true}\n" || continued {
		t.Fatalf("start check = %q, continued %t, %v", out.String(), continued, err)
	}
}

func TestCheckStartReportsWhyAnApplicationCannotStart(t *testing.T) {
	application := errors.New("password=hunter2")
	built := func(module foundation.Module) cli.Handler[arguments] {
		return func(ctx context.Context, _ arguments, _ cli.Streams) error {
			app, err := foundation.NewBuilder().Register(module).Build(ctx)
			if err != nil {
				return err
			}
			return app.Run(ctx, foundation.Worker)
		}
	}
	for _, test := range []struct {
		name string
		run  cli.Handler[arguments]
		text string
		want string
		is   error
	}{
		{"application error", func(context.Context, arguments, cli.Streams) error {
			return errors.Join(fault.New(fault.Missing, "hunter2"), application)
		}, "", `"types":["*errors.joinError"`, application},
		{"application error in a module", built(foundation.Module{Name: "vision", OnRegister: func(*foundation.Registrar) error { return application }}), "register provider vision failed", `"*errors.errorString"`, application},
		{"framework error", built(foundation.Module{Name: "vision"}), "missing: kernel worker is not registered", `"code":"missing"`, fault.Missing},
		{"panic", func(context.Context, arguments, cli.Streams) error { panic("password=hunter2") }, "panicked: run CLI command panicked", `"frames":[{"function":`, fault.Panicked},
		{"no application", func(context.Context, arguments, cli.Streams) error { return nil }, "invalid: the command ended without starting an application", `"code":"invalid"`, fault.Invalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out strings.Builder
			_, err := checkStart(t, serviceCommand(nil, test.run), &out)
			if !errors.Is(err, test.is) || cli.Status(err) != cli.Failure {
				t.Fatalf("start check error = %v", err)
			}
			var answer struct {
				CanStart   *bool
				Error      string
				Diagnostic json.RawMessage
			}
			decoder := json.NewDecoder(strings.NewReader(strings.ReplaceAll(out.String(), "can_start", "CanStart")))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&answer); err != nil || strings.Count(out.String(), "\n") != 1 || strings.Contains(out.String(), "hunter2") {
				t.Fatalf("start check answer = %q, %v", out.String(), err)
			}
			if answer.CanStart == nil || *answer.CanStart || answer.Error != test.text || !strings.Contains(string(answer.Diagnostic), test.want) {
				t.Errorf("start check answer = %s", out.String())
			}
		})
	}
	if _, err := checkStart(t, serviceCommand(new(atomic.Int32), nil), brokenWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("a lost answer was reported as a successful check", err)
	}
}

func TestCheckStartIsAcceptedOnlyFromDeclaredCommandsAndBeforeTheName(t *testing.T) {
	plain, err := command().Declare(func(foundation.Resolver) (cli.Handler[arguments], error) {
		return func(context.Context, arguments, cli.Streams) error { return nil }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		declaration cli.Declaration
		args        []string
		want        cli.ExitCode
	}{
		{plain, []string{cli.CheckStart, "greet", "--name", "Ada"}, cli.InvalidUsage},
		{plain, []string{cli.CheckStart, "greet", "--help"}, cli.InvalidUsage},
		{serviceCommand(nil, nil), []string{cli.CheckStart, "greet", "--help", "--name", "Ada"}, cli.Success},
		{serviceCommand(nil, nil), []string{cli.CheckStart}, cli.InvalidUsage},
		{serviceCommand(nil, nil), []string{cli.CheckStart, "greet"}, cli.InvalidUsage},
		{serviceCommand(nil, nil), []string{cli.CheckStart, "unknown"}, cli.InvalidUsage},
		{serviceCommand(nil, nil), []string{"greet", cli.CheckStart, "--name", "Ada"}, cli.InvalidUsage},
		{serviceCommand(nil, nil), []string{cli.DuringMaintenance, cli.CheckStart, "greet", "--name", "Ada"}, cli.InvalidUsage},
	} {
		registry, err := cli.New(test.declaration)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := registry.Parse(test.args, io.Discard); cli.Status(err) != test.want {
			t.Errorf("%v = %d, want %d: %v", test.args, cli.Status(err), test.want, err)
		}
	}
	registry, _ := cli.New(serviceCommand(nil, nil))
	if description := registry.Describe()[0]; !description.CheckStart || description.Maintenance {
		t.Fatalf("description = %+v", description)
	}
}
