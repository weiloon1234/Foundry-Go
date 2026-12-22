package lease

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

type releaseOrderBackend struct{}

func (releaseOrderBackend) LeaseAcquire(context.Context, Key, Owner, time.Duration) (bool, error) {
	return true, nil
}
func (releaseOrderBackend) LeaseRenew(context.Context, Key, Owner, time.Duration) (bool, error) {
	return true, nil
}
func (releaseOrderBackend) LeaseRelease(context.Context, Key, Owner) (bool, error) { return true, nil }
func TestReleaseObservesPreviouslyCanceledManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, err := NewManager(releaseOrderBackend{}, DefaultConfig(keyspace.Namespace{Application: "test", Environment: "release-order"}))
		if err != nil {
			t.Fatal(err)
		}
		parent, unlink := contextlink.Link(t.Context(), m.ctx)
		key, _ := NewKey(m.config.Namespace, "test", "a")
		owner, _ := NewOwner()
		guard := newGuard(m, parent, unlink, key, owner, time.Second, time.Now().Add(time.Second), false, nil)
		// Cancellation precedes release; its AfterFunc may still be queued. It must
		// retain failure attribution rather than appear to be an ordinary release.
		m.cancel()
		if err := guard.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := guard.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation was hidden by release: %v", err)
		}
		m.Close(t.Context())
	})
}

type countingReleaseBackend struct {
	releaseOrderBackend
	releases *atomic.Int32
}

func (b countingReleaseBackend) LeaseRelease(context.Context, Key, Owner) (bool, error) {
	b.releases.Add(1)
	return true, nil
}

// Export hands off after it has checked that the guard is live. A release that
// lands between the two must win, or nobody would remove the key.
func TestHandOffAndReleaseHaveOneWinner(t *testing.T) {
	for _, first := range []string{"release", "export"} {
		t.Run(first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var releases atomic.Int32
				m, err := NewManager(countingReleaseBackend{releases: &releases}, DefaultConfig(keyspace.Namespace{Application: "test", Environment: "hand-off"}))
				if err != nil {
					t.Fatal(err)
				}
				parent, unlink := contextlink.Link(t.Context(), m.ctx)
				key, _ := NewKey(m.config.Namespace, "test", "a")
				owner, _ := NewOwner()
				guard := newGuard(m, parent, unlink, key, owner, time.Second, time.Now().Add(time.Second), false, nil)
				want, cause := int32(0), ErrExported
				if first == "release" {
					want, cause = 1, ErrReleased
					guard.cancel(ErrReleased)
					if err := guard.handOff(); !errors.Is(err, ErrReleased) {
						t.Fatal("export took over a released guard", err)
					}
				} else if err := guard.handOff(); err != nil {
					t.Fatal(err)
				}
				if err := guard.Release(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := releases.Load(); got != want {
					t.Fatal("key removals", got, "want", want)
				}
				if err := guard.handOff(); !errors.Is(err, cause) {
					t.Fatal("ended guard was handed off again", err)
				}
				if err := m.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
