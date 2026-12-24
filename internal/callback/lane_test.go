package callback_test

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/goroutinetest"
)

func TestLaneKeepsTheContractOfIsolated(t *testing.T) {
	cause := errors.New("private cause")
	var lane callback.Lane
	defer lane.Close()
	for _, mode := range []string{"success", "error", "exit", "panic", "exit", "success"} {
		t.Run(mode, func(t *testing.T) {
			cleaned := 0
			run := func(isolated func(string, func() error) error) error {
				return isolated("operation", func() error {
					defer func() { cleaned++ }()
					switch mode {
					case "error":
						return cause
					case "panic":
						panickingHelper()
					case "exit":
						runtime.Goexit()
					}
					return nil
				})
			}
			want, got := run(callback.Isolated), run(lane.Isolated)
			if cleaned != 2 {
				t.Fatal("returned before the callback's deferred calls had run")
			}
			if (got == nil) != (mode == "success") || (want == nil) != (got == nil) {
				t.Fatal(want, got)
			}
			if got == nil {
				return
			}
			if got.Error() != want.Error() || errors.Is(got, cause) != errors.Is(want, cause) || errors.Is(got, fault.Panicked) != errors.Is(want, fault.Panicked) {
				t.Fatalf("got %q, want %q", got, want)
			}
			var gotFault, wantFault *fault.Error
			if errors.As(want, &wantFault) && (!errors.As(got, &gotFault) || len(gotFault.Frames()) == 0 != (len(wantFault.Frames()) == 0)) {
				t.Fatal("source frames of the panic lost")
			}
		})
	}
}

// The lane must not depend on the thread of either side: with iter.Pull each of
// these locks ends the test binary.
func TestLaneAllowsThreadLocksOnBothSides(t *testing.T) {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		var lane callback.Lane
		defer lane.Close()
		for _, mode := range []string{"", "lock", "", "lock and exit", "", "lock and panic", ""} {
			runtime.LockOSThread()
			err := lane.Isolated("operation", func() error {
				switch mode {
				case "lock":
					runtime.LockOSThread()
				case "lock and exit":
					runtime.LockOSThread()
					runtime.Goexit()
				case "lock and panic":
					runtime.LockOSThread()
					panickingHelper()
				}
				return nil
			})
			if errors.Is(err, fault.Panicked) != strings.HasPrefix(mode, "lock and") {
				t.Errorf("%q: %v", mode, err)
			}
			if mode != "" {
				runtime.UnlockOSThread()
			}
		}
	}()
	<-ended
}

func TestLaneSharesOneGoroutineAndEndsIt(t *testing.T) {
	var lane callback.Lane
	used := func() (id string) {
		if err := lane.Isolated("operation", func() error { id = goroutinetest.Number(); return nil }); err != nil {
			t.Fatal(err)
		}
		return id
	}
	shared := used()
	if shared == goroutinetest.Number() || used() != shared || used() != shared {
		t.Fatal("the callbacks did not share a goroutine of their own")
	}
	if err := lane.Isolated("operation", func() error { runtime.Goexit(); return nil }); !errors.Is(err, fault.Panicked) {
		t.Fatal(err)
	}
	second := used()
	if second == shared {
		t.Fatal("a goroutine that has exited ran another callback")
	}
	lane.Close()
	lane.Close()
	goroutinetest.RequireEnded(t, shared)
	goroutinetest.RequireEnded(t, second)
	if err := lane.Isolated("operation", func() error { return nil }); err != nil {
		t.Fatal("a closed lane did not start again", err)
	}
	lane.Close()
}
