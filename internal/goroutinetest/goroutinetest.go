// Package goroutinetest says in tests which goroutine runs a callback, whether it
// has ended, and how many goroutines an operation starts.
package goroutinetest

import (
	"bytes"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

// Number identifies the calling goroutine.
func Number() string {
	var stack [64]byte
	return strings.Fields(string(stack[:runtime.Stack(stack[:], false)]))[1]
}

// RequireEnded waits until the goroutine with this number has ended.
func RequireEnded(t testing.TB, number string) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("goroutine "+number+" ")) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("goroutine " + number + " has not ended")
		}
	}
}

// Started counts the goroutines that the program starts while run runs. The
// runtime and earlier tests can add a few of their own.
func Started(run func()) int {
	before := created()
	run()
	return created() - before
}

func created() int {
	sample := []metrics.Sample{{Name: "/sched/goroutines-created:goroutines"}}
	metrics.Read(sample)
	return int(sample[0].Value.Uint64())
}
