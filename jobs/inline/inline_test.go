package inline_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/inline"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

type Welcome struct {
	User string `json:"user"`
}

type Audit struct {
	Note string `json:"note"`
}

func TestSyncDriverRunsJobsInlineWithWorkerSemantics(t *testing.T) {
	clock := testkit.NewClock(time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC))
	config := memory.DefaultConfig()
	config.Clock = clock
	backend, err := inline.New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	policy := jobs.DefaultPolicy("default")
	policy.Backoff, policy.Jitter = []time.Duration{time.Minute}, 0
	welcome := jobs.Define[Welcome]("welcome", 1, policy)
	audit := jobs.Define[Audit]("audit", 1, jobs.DefaultPolicy("audit"))
	var dispatcher *jobs.Dispatcher
	var order []string
	var fail atomic.Bool
	welcomeDeclaration, err := welcome.DeclareWith(func(ctx context.Context, w Welcome) error {
		order = append(order, "welcome:"+w.User)
		// A dispatch from a running handler runs after this handler returns.
		if _, err := audit.Dispatch(ctx, dispatcher, Audit{Note: w.User}, jobs.Options[Audit]{}); err != nil {
			return err
		}
		order = append(order, "welcome-done")
		if fail.Load() {
			return errors.New("provider down")
		}
		return nil
	}, jobs.HandlerOptions[Welcome]{Middleware: []jobs.Middleware[Welcome]{{Before: func(context.Context, Welcome) error { order = append(order, "before"); return nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	auditDeclaration, err := audit.Declare(func(_ context.Context, a Audit) error { order = append(order, "audit:"+a.Note); return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(welcomeDeclaration, auditDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err = jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "inline", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := welcome.Dispatch(t.Context(), dispatcher, Welcome{User: "ada"}, jobs.Options[Welcome]{})
	if err != nil || !receipt.Inserted {
		t.Fatal(receipt, err)
	}
	want := []string{"before", "welcome:ada", "welcome-done", "audit:ada"}
	if len(order) != len(want) {
		t.Fatal("inline order", order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatal("inline order", order)
		}
	}
	record, err := welcome.Inspect(t.Context(), dispatcher, receipt.ID, "")
	if stored, _ := record.Get(); err != nil || stored.State != jobs.Succeeded {
		t.Fatal("inline job was not finalized", err)
	}
	// A failure is recorded on the job and retried once due, not returned.
	fail.Store(true)
	receipt, err = welcome.Dispatch(t.Context(), dispatcher, Welcome{User: "bob"}, jobs.Options[Welcome]{})
	if err != nil {
		t.Fatal("handler failure was returned from Dispatch", err)
	}
	record, _ = welcome.Inspect(t.Context(), dispatcher, receipt.ID, "")
	if stored, _ := record.Get(); stored.State != jobs.Waiting || stored.Attempts != 1 {
		t.Fatal("failed inline attempt not scheduled for retry", stored.State, stored.Attempts)
	}
	fail.Store(false)
	if processed, err := dispatcher.RunPending(t.Context(), "default"); err != nil || processed != 0 {
		t.Fatal("retry ran before it was due", processed, err)
	}
	clock.Advance(time.Minute)
	// The due retry runs, followed by the audit job its handler dispatched.
	if processed, err := dispatcher.RunPending(t.Context(), "default"); err != nil || processed != 2 {
		t.Fatal("due retry did not run", processed, err)
	}
	record, _ = welcome.Inspect(t.Context(), dispatcher, receipt.ID, "")
	if stored, _ := record.Get(); stored.State != jobs.Succeeded || stored.Attempts != 2 {
		t.Fatal("retry outcome", stored.State, stored.Attempts)
	}
}

func TestRunPendingRequiresAnInlineBackend(t *testing.T) {
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	definition := jobs.Define[Welcome]("welcome", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(func(context.Context, Welcome) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "inline", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.RunPending(t.Context(), "default"); !errors.Is(err, fault.Invalid) {
		t.Fatal("queued backend executed inline", err)
	}
}

// Guide (docs/guides/jobs.md): the sync driver uses the same admission path as a
// worker, and while maintenance is paused both hold reservations at one gate.
// An inline dispatch under a paused gate must not run its handler until resume.
func TestSyncDriverHoldsReservationsWhileMaintenanceIsPaused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, err := inline.New(memory.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = backend.Close() })
		welcome := jobs.Define[Welcome]("welcome", 1, jobs.DefaultPolicy("default"))
		var calls atomic.Int32
		declaration, err := welcome.Declare(func(context.Context, Welcome) error { calls.Add(1); return nil })
		if err != nil {
			t.Fatal(err)
		}
		var logs bytes.Buffer
		key := foundation.NewKey[*jobs.Dispatcher]("inline.dispatcher")
		config := jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "inline", Environment: "test"})
		module := jobs.ConnectionModule("inline", key, config, nil, func(foundation.Resolver) (jobs.Backend, []jobs.Declaration, error) {
			return backend, []jobs.Declaration{declaration}, nil
		})
		app, err := foundation.NewBuilder(foundation.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).Register(module).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
		dispatcher, err := foundation.Resolve(app.Services(), key)
		if err != nil {
			t.Fatal(err)
		}
		// A service can already have an inline worker when its provider boots.
		if _, err := dispatcher.RunPending(t.Context(), "default"); err != nil {
			t.Fatal(err)
		}
		if err := app.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		gate := app.Maintenance()
		if err := gate.Set(true); err != nil {
			t.Fatal(err)
		}
		type outcome struct {
			receipt jobs.Receipt[Welcome]
			err     error
		}
		dispatch := func(ctx context.Context, user string) <-chan outcome {
			done := make(chan outcome, 1)
			go func() {
				receipt, err := welcome.Dispatch(maintenance.WithContext(ctx, gate), dispatcher, Welcome{User: user}, jobs.Options[Welcome]{})
				done <- outcome{receipt, err}
			}()
			return done
		}
		checkLogs := func(held, resumed int) {
			t.Helper()
			if output := logs.String(); strings.Count(output, `level=WARN msg="job reservations held by maintenance"`) != held ||
				strings.Count(output, `level=INFO msg="job reservations resumed after maintenance"`) != resumed {
				t.Fatalf("want %d hold and %d resume records: %s", held, resumed, output)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cancelled := dispatch(ctx, "ada")
		synctest.Wait()
		checkLogs(1, 0)
		otherCtx, cancelOther := context.WithCancel(t.Context())
		defer cancelOther()
		other := dispatch(otherCtx, "alan")
		synctest.Wait()
		cancel()
		if result := <-cancelled; result.err != nil || !result.receipt.Inserted {
			t.Fatalf("cancelled waiter lost its accepted job: %+v", result)
		}
		// One waiter is left, so the log still says that this pause holds reservations.
		third := dispatch(otherCtx, "alonzo")
		synctest.Wait()
		checkLogs(1, 0)
		cancelOther()
		<-other
		<-third
		if err := gate.Set(false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		checkLogs(1, 0)
		if err := gate.Set(true); err != nil {
			t.Fatal(err)
		}
		dispatched := dispatch(t.Context(), "grace")
		synctest.Wait()
		checkLogs(2, 0)
		ranWhilePaused := calls.Load()
		if err := gate.Set(false); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		result := <-dispatched
		if result.err != nil {
			t.Fatal(result.err)
		}
		if ranWhilePaused != 0 || calls.Load() != 4 {
			t.Fatalf("inline handler ran %d time(s) before resume; %d total (want 0 and 4)", ranWhilePaused, calls.Load())
		}
		checkLogs(2, 1)
	})
}

// Guide (docs/guides/jobs.md): the sync dispatcher "runs each accepted job
// synchronously in the dispatching caller". A context saved from a finished inline run
// must not strand a later dispatch: the job runs before Dispatch returns.
func TestSyncDriverRunsDispatchMadeWithContextSavedFromACompletedRun(t *testing.T) {
	backend, err := inline.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	welcome := jobs.Define[Welcome]("welcome", 1, jobs.DefaultPolicy("default"))
	audit := jobs.Define[Audit]("audit", 1, jobs.DefaultPolicy("audit"))
	var saved context.Context
	var audited atomic.Int32
	welcomeDeclaration, err := welcome.Declare(func(ctx context.Context, _ Welcome) error {
		saved = context.WithoutCancel(ctx)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	auditDeclaration, err := audit.Declare(func(context.Context, Audit) error { audited.Add(1); return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(welcomeDeclaration, auditDeclaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "inline", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := welcome.Dispatch(t.Context(), dispatcher, Welcome{User: "ada"}, jobs.Options[Welcome]{}); err != nil || saved == nil {
		t.Fatal("outer dispatch", err)
	}
	receipt, err := audit.Dispatch(saved, dispatcher, Audit{Note: "late"}, jobs.Options[Audit]{})
	if err != nil || !receipt.Inserted {
		t.Fatal(receipt, err)
	}
	record, err := audit.Inspect(t.Context(), dispatcher, receipt.ID, "")
	if stored, _ := record.Get(); err != nil || audited.Load() != 1 || stored.State != jobs.Succeeded {
		t.Fatalf("the job dispatched with a context from a completed run did not run before Dispatch returned: handler calls=%d state=%s %v", audited.Load(), stored.State, err)
	}
}
