package testkit_test

import (
	"errors"
	"fmt"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/testkit"
)

// failingTest records Fatalf and ends the calling goroutine, as a real test does.
type failingTest struct {
	testing.TB
	message string
}

func (t *failingTest) Helper() {}
func (t *failingTest) Fatalf(format string, args ...any) {
	t.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// failure runs call with a recording test and returns its failure, if any.
func failure(t *testing.T, call func(t testing.TB)) string {
	t.Helper()
	recorder := &failingTest{TB: t}
	done := make(chan struct{})
	go func() { defer close(done); call(recorder) }()
	<-done
	return recorder.message
}

func TestEventuallyReturnsOnceTheCheckPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, calls := time.Now(), 0
		testkit.Eventually(t, time.Second, func() error {
			if calls++; time.Since(start) < 100*time.Millisecond {
				return errors.New("not yet")
			}
			return nil
		})
		if waited := time.Since(start); waited != 100*time.Millisecond || calls != 21 {
			t.Fatal("wrong wait", waited, calls)
		}
		start = time.Now()
		testkit.Eventually(t, 0, func() error { return nil })
		if time.Since(start) != 0 {
			t.Fatal("a state that is already there was waited for")
		}
	})
}

func TestEventuallyFailsWithTheLastState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, calls := time.Now(), 0
		message := failure(t, func(t testing.TB) {
			testkit.Eventually(t, 50*time.Millisecond, func() error { calls++; return fmt.Errorf("%d messages, want 40", calls) })
		})
		if message != "still not true after 50ms: 11 messages, want 40" || time.Since(start) != 50*time.Millisecond {
			t.Fatal(message, time.Since(start))
		}
	})
}

// A check that itself needs longer than the limit is asked once more, so a slow
// computer does not turn a state that was reached into a failure.
func TestEventuallyChecksOnceAfterTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		testkit.Eventually(t, 10*time.Millisecond, func() error {
			if calls++; calls == 1 {
				time.Sleep(time.Second)
				return errors.New("slow")
			}
			return nil
		})
		if calls != 2 {
			t.Fatal("wrong number of checks", calls)
		}
	})
}
