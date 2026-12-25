package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/testkit"
	jobstest "github.com/weiloon1234/Foundry-Go/testkit/jobs"
)

type Work struct {
	Number int `json:"number"`
}

func TestMemoryHarnessKeepsTypedRegistrationDeduplicationAndIsolation(t *testing.T) {
	source := testkit.NewClock(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	definition := jobs.Define[Work]("test.work", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	var retained *jobstest.Harness
	var id jobs.ID[Work]
	t.Run("owner", func(t *testing.T) {
		retained = jobstest.New(t, source, declaration)
		other := jobstest.New(t, source, declaration)
		if retained.Namespace == other.Namespace {
			t.Fatal("test queue namespace reused")
		}
		pending, err := definition.Capture(t.Context(), Work{Number: 7}, jobs.Options[Work]{})
		if err != nil {
			t.Fatal(err)
		}
		id = pending.ID()
		first, err := pending.Dispatch(t.Context(), retained.Dispatcher)
		if err != nil || !first.Inserted {
			t.Fatal(err)
		}
		second, err := pending.Dispatch(t.Context(), retained.Dispatcher)
		if err != nil || second.Inserted {
			t.Fatal("duplicate dispatch changed acceptance", err)
		}
		jobstest.AssertState(t, definition, retained.Dispatcher, id, "", jobs.Waiting)
		found, err := definition.Inspect(t.Context(), other.Dispatcher, id, "")
		if err != nil || found.IsSet() {
			t.Fatal("separate test backend shared records", err)
		}
		wrong := jobs.Define[Work]("test.undeclared", 1, jobs.DefaultPolicy("default"))
		if _, err := wrong.Dispatch(t.Context(), retained.Dispatcher, Work{}, jobs.Options[Work]{}); err == nil {
			t.Fatal("test bypassed registration")
		}
	})
	if _, err := definition.Inspect(t.Context(), retained.Dispatcher, id, ""); !errors.Is(err, fault.Closed) {
		t.Fatal("cleanup did not close backend", err)
	}
}

// failures records assertion failures instead of failing the enclosing test.
type failures struct {
	testing.TB
	messages []string
}

func (f *failures) Errorf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

func TestPushedAssertionsMatchTypedPayloadsWithoutPrintingThem(t *testing.T) {
	definition := jobs.Define[Work]("test.pushed", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := jobstest.New(t, testkit.NewClock(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)), declaration)
	for _, number := range []int{41, 42} {
		if _, err := definition.Dispatch(t.Context(), h.Dispatcher, Work{Number: number}, jobs.Options[Work]{}); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(w Work) bool { return w.Number == 42 }
	jobstest.AssertPushed(t, h.Dispatcher, definition, "", answer)
	jobstest.AssertNotPushed(t, h.Dispatcher, definition, "", func(w Work) bool { return w.Number == 7 })
	jobstest.AssertPushedCount(t, h.Dispatcher, definition, "", nil, 2)
	recorded := &failures{TB: t}
	jobstest.AssertNotPushed(recorded, h.Dispatcher, definition, "", answer)
	jobstest.AssertPushedCount(recorded, h.Dispatcher, definition, "", answer, 2)
	if len(recorded.messages) != 2 || strings.Contains(strings.Join(recorded.messages, " "), "42") {
		t.Fatal("assertion failures missing or exposed a payload", recorded.messages)
	}
}

// failingTest records Fatalf and ends the calling goroutine, as a real test does.
type failingTest struct {
	testing.TB
	message string
}

func (t *failingTest) Helper() {}
func (t *failingTest) Fatal(args ...any) {
	t.message = fmt.Sprint(args...)
	runtime.Goexit()
}
func (t *failingTest) Fatalf(format string, args ...any) { t.Fatal(fmt.Sprintf(format, args...)) }

func TestAwaitStateFollowsAJobToItsState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := jobs.DefaultPolicy("default")
		policy.Attempts, policy.Backoff, policy.Jitter = 2, []time.Duration{time.Minute}, 0
		definition := jobs.Define[Work]("test.awaited", 1, policy)
		declaration, err := definition.Declare(func(ctx context.Context, work Work) error {
			if work.Number == 1 {
				return nil
			}
			return errors.New("private error")
		})
		if err != nil {
			t.Fatal(err)
		}
		h := jobstest.New(t, clock.System{}, declaration)
		worker, err := jobs.NewWorker(h.Backend, h.Registry, jobs.DefaultWorkerConfig(h.Namespace, "default"))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- worker.Run(t.Context()) }()
		defer func() {
			if err := worker.Stop(context.Background()); err != nil {
				t.Error(err)
			}
			<-done
		}()
		newID := func() jobs.ID[Work] {
			id, err := jobs.NewID[Work]()
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		dispatch := func(number int, id jobs.ID[Work]) jobs.ID[Work] {
			receipt, err := definition.Dispatch(t.Context(), h.Dispatcher, Work{Number: number}, jobs.Options[Work]{ID: id})
			if err != nil {
				t.Fatal(err)
			}
			return receipt.ID
		}
		wait := func(id jobs.ID[Work], want jobs.State) (string, time.Duration) {
			recorder, finished, start := &failingTest{TB: t}, make(chan struct{}), time.Now()
			go func() {
				defer close(finished)
				jobstest.AwaitState(recorder, definition, h.Dispatcher, id, "", want)
			}()
			<-finished
			return recorder.message, time.Since(start)
		}

		// The job arrives while the test already waits, as from an outbox.
		id := newID()
		time.AfterFunc(3*time.Second, func() { dispatch(1, id) })
		if record := jobstest.AwaitState(t, definition, h.Dispatcher, id, "", jobs.Succeeded); record.State != jobs.Succeeded || record.Attempts != 1 {
			t.Fatal(record.State, record.Attempts)
		}

		// A job that waits for its next attempt keeps the test waiting; one that ended does not.
		id = dispatch(66, jobs.ID[Work]{})
		message, waited := wait(id, jobs.Succeeded)
		if !strings.HasPrefix(message, "still not true after 10s: job test.awaited v1 in queue default is waiting, want succeeded: 1 of 2 attempts started, reasons handler_failed, available at 20") || waited != 10*time.Second {
			t.Fatal(message, waited)
		}
		time.Sleep(time.Minute)
		message, waited = wait(id, jobs.Succeeded)
		if message != "job test.awaited v1 in queue default is failed, want succeeded: 2 of 2 attempts started, reasons handler_failed, handler_failed" || waited != 0 {
			t.Fatal(message, waited)
		}

		message, _ = wait(newID(), jobs.Succeeded)
		if message != "still not true after 10s: job test.awaited v1 in queue default does not exist, want succeeded; Definition.On dispatches to the default queue of its connection" {
			t.Fatal(message)
		}
	})
}
