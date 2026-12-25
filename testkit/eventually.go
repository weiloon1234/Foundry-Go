package testkit

import (
	"testing"
	"time"
)

// eventuallyInterval is the pause between two checks of Eventually.
const eventuallyInterval = 5 * time.Millisecond

// Eventually calls check until it returns nil, and fails the test when that did
// not happen within the given time. The failure shows the last error, so let it
// name the state that was found. Use it for work that another goroutine or process
// finishes, instead of time.Sleep. testkit/jobs.AwaitState waits for a job and
// testkit/schedule for a scheduled run.
//
// check runs on the calling goroutine, so it can call t.Fatal for a state that
// waiting cannot repair.
//
// Example:
//
//	testkit.Eventually(t, 10*time.Second, func() error {
//		if sent := mailer.Snapshot().Accepted; sent != 1 {
//			return fmt.Errorf("the mailer accepted %d messages, want 1", sent)
//		}
//		return nil
//	})
func Eventually(t testing.TB, within time.Duration, check func() error) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		// Decided before the check, so that one check always follows the deadline.
		last := !time.Now().Before(deadline)
		err := check()
		if err == nil {
			return
		}
		if last {
			t.Fatalf("still not true after %s: %v", within, err)
		}
		time.Sleep(eventuallyInterval)
	}
}
