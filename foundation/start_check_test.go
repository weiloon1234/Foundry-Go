package foundation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
)

func TestStartCheckEndsWhereThePreparedApplicationWouldStart(t *testing.T) {
	var events journal
	module := foundation.Module{Name: "service", OnRegister: func(r *foundation.Registrar) error {
		for _, kind := range []foundation.KernelKind{foundation.HTTP, foundation.Worker, foundation.CLI} {
			if err := r.Kernel(kind, func(*foundation.Runtime) (foundation.Kernel, error) {
				events.add("kernel")
				return foundation.KernelFunc(func(context.Context) error { return nil }), nil
			}); err != nil {
				return err
			}
		}
		return nil
	}, OnBoot: func(context.Context, *foundation.Runtime) error { events.add("boot"); return nil }}

	for _, test := range []struct {
		name    string
		run     func(context.Context, *foundation.App) error
		reached bool
		want    error
		state   foundation.State
	}{
		{"one kernel", func(ctx context.Context, app *foundation.App) error { return app.Run(ctx, foundation.HTTP) }, true, fault.Conflict, foundation.Stopped},
		{"several kernels", func(ctx context.Context, app *foundation.App) error {
			return app.RunKernels(ctx, foundation.HTTP, foundation.Worker)
		}, true, fault.Conflict, foundation.Stopped},
		{"one-shot command", func(ctx context.Context, app *foundation.App) error {
			return app.RunCLI(ctx, func(context.Context) error { events.add("command"); return nil })
		}, true, fault.Conflict, foundation.Stopped},
		{"start", func(ctx context.Context, app *foundation.App) error { return app.Start(ctx) }, true, fault.Conflict, foundation.Prepared},
		{"missing kernel", func(ctx context.Context, app *foundation.App) error { return app.Run(ctx, foundation.Scheduler) }, false, fault.Missing, foundation.Prepared},
		{"stopped application", func(ctx context.Context, app *foundation.App) error {
			return errors.Join(stop(t, app), app.Run(ctx, foundation.HTTP))
		}, false, fault.Conflict, foundation.Stopped},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := build(t, module)
			ctx, check := lifecycle.WithStartCheck(t.Context())
			if err := test.run(ctx, app); !errors.Is(err, test.want) || check.Reached() != test.reached || app.State() != test.state {
				t.Fatalf("start check = %v, reached %t, application %s", err, check.Reached(), app.State())
			}
			if started := events.all(); len(started) != 0 {
				t.Fatalf("start check ran %v", started)
			}
		})
	}

	t.Run("running application", func(t *testing.T) {
		app := build(t, module)
		if err := app.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, check := lifecycle.WithStartCheck(t.Context())
		if err := app.Run(ctx, foundation.HTTP); !errors.Is(err, fault.Conflict) || check.Reached() {
			t.Fatalf("start check of a running application = %v, reached %t", err, check.Reached())
		}
		if started := events.all(); len(started) != 1 || started[0] != "boot" {
			t.Fatalf("start check ran %v", started)
		}
	})
}
