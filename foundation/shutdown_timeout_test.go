package foundation_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func TestCompletedShutdownKeepsTimeoutClassificationWhenCleanupFails(t *testing.T) {
	sentinel := errors.New("cleanup sentinel")
	tests := []struct {
		name    string
		hook    func(context.Context) error
		timeout bool
		cause   bool
		own     bool
	}{
		{"hook error after expiry", func(ctx context.Context) error {
			<-ctx.Done()
			return errors.Join(ctx.Err(), sentinel)
		}, true, true, true},
		{"hook nil after expiry", func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}, true, true, false},
		{"hook timeout after expiry", func(ctx context.Context) error {
			<-ctx.Done()
			return safeerror.WrapFault(fault.Timeout, "hook gave up", ctx.Err())
		}, true, true, false},
		{"hook error within budget", func(context.Context) error { return sentinel }, false, false, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(20 * time.Millisecond)).Register(foundation.Module{Name: "a", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
				return r.OnShutdown("resource", test.hook)
			}}).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := app.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			err = stop(t, app)
			if errors.Is(err, fault.Timeout) != test.timeout || errors.Is(err, context.DeadlineExceeded) != test.cause || errors.Is(err, sentinel) != test.own {
				t.Fatalf("timeout=%v deadline=%v sentinel=%v, want %v %v %v: %v", errors.Is(err, fault.Timeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, sentinel), test.timeout, test.cause, test.own, err)
			}
			count := 0
			errorgraph.Walk(err, func(current error) bool {
				if failure, ok := current.(*fault.Error); ok && failure.Code() == fault.Timeout {
					count++
				}
				return true
			})
			if want := map[bool]int{true: 1, false: 0}[test.timeout]; count != want {
				t.Fatalf("timeout recorded %d times, want %d", count, want)
			}
		})
	}
}

// A shutdown that exceeded the budget reports fault.Timeout when it completes,
// also when no cleanup callback exists to notice the expired deadline.
func TestCompletedShutdownWithoutCleanupsReportsExceededBudget(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(20 * time.Millisecond)).Register(foundation.Module{Name: "a", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		return r.Go("held", func(context.Context) error {
			close(entered)
			<-release // ignores cancellation, then returns nil
			return nil
		})
	}}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-entered
	// The first wait is bounded past the budget, so the budget has expired
	// before the task is released.
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := app.Shutdown(ctx); !errors.Is(err, fault.Timeout) {
		t.Fatal("held task did not keep shutdown pending", err)
	}
	close(release)
	<-app.Done()
	if err := stop(t, app); !errors.Is(err, fault.Timeout) {
		t.Fatalf("shutdown that outlived its budget completed with %v", err)
	}
}
