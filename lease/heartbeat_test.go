package lease_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
)

var errOutage = errors.New("connection refused")

// outage is a memory authority whose renewals run answer instead while down.
func outage(t *testing.T, down func() bool, answer func(context.Context) error) wrapped {
	t.Helper()
	b, err := memory.New(4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return wrapped{Backend: b, renew: func(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
		if down() {
			return false, answer(ctx)
		}
		return b.LeaseRenew(ctx, key, owner, ttl)
	}}
}

// The confirmed window outlives a short outage, whether the authority refuses a
// command at once or never answers it. After it the renewals return to their pace.
func TestHeartbeatKeepsWorkThroughShortOutage(t *testing.T) {
	for name, answer := range map[string]func(context.Context) error{
		"refused":   func(context.Context) error { return errOutage },
		"no answer": func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const ttl = 6 * time.Second
				start := time.Now()
				// The first renewal is due after two seconds.
				backend := outage(t, func() bool { at := time.Since(start); return at >= 1900*time.Millisecond && at < 3400*time.Millisecond }, answer)
				var confirmed []time.Duration
				renew := backend.renew
				backend.renew = func(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
					ok, err := renew(ctx, key, owner, ttl)
					if ok {
						confirmed = append(confirmed, time.Since(start))
					}
					return ok, err
				}
				_, l := manager(t, backend, func(c *lease.Config) { c.OperationTimeout = time.Minute })
				ran, err := l.With(t.Context(), "a", ttl, 0, func(ctx context.Context) error {
					select {
					case <-ctx.Done():
						t.Errorf("work canceled after %v: %v", time.Since(start), context.Cause(ctx))
					case <-time.After(5 * ttl):
					}
					if _, ok, err := l.TryAcquire(context.Background(), "a", ttl); ok || err != nil {
						t.Error("another owner got the lease", ok, err)
					}
					return nil
				})
				if !ran || err != nil {
					t.Fatal(ran, err)
				}
				if len(confirmed) < 2 {
					t.Fatal("renewals", confirmed)
				}
				for i, at := range confirmed[1:] {
					if at-confirmed[i] != ttl/3 {
						t.Fatal("renewals", confirmed)
					}
				}
			})
		})
	}
}

// An outage that lasts ends the work exactly when the window of the last
// confirmed renewal ends: 1% of the TTL and 2ms before the authority's expiry.
func TestHeartbeatStopsWorkWithTheConfirmedWindow(t *testing.T) {
	for name, answer := range map[string]func(context.Context) error{
		"refused":           func(context.Context) error { return errOutage },
		"no answer":         func(ctx context.Context) error { <-ctx.Done(); return errOutage },
		"ignores the limit": func(context.Context) error { time.Sleep(time.Minute); return errOutage },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const ttl = 6 * time.Second
				start := time.Now()
				// Renewals after two and four seconds succeed; the one after six fails.
				backend := outage(t, func() bool { return time.Since(start) > 5*time.Second }, answer)
				_, l := manager(t, backend, func(c *lease.Config) { c.OperationTimeout = time.Minute })
				var lasted time.Duration
				ran, err := l.With(t.Context(), "a", ttl, 0, func(ctx context.Context) error {
					<-ctx.Done()
					lasted = time.Since(start)
					return nil
				})
				if want := 4*time.Second + ttl - ttl/100 - 2*time.Millisecond; lasted != want {
					t.Error("work ended after", lasted, "want", want)
				}
				if !ran || !errors.Is(err, lease.ErrLost) || name == "refused" && !errors.Is(err, errOutage) {
					t.Fatal(ran, err)
				}
			})
		})
	}
}

// The answer that the owner no longer holds the key is final.
func TestHeartbeatStopsWorkAtOnceWhenOwnershipIsDenied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, l := manager(t, nil, nil)
		start := time.Now()
		ran, err := l.With(t.Context(), "a", 6*time.Second, 0, func(ctx context.Context) error {
			if removed, err := l.ForceRelease(ctx, "a"); err != nil || !removed {
				t.Error(removed, err)
			}
			<-ctx.Done()
			if lasted := time.Since(start); lasted != 2*time.Second {
				t.Error("work ended after", lasted)
			}
			return nil
		})
		if !ran || !errors.Is(err, lease.ErrLost) {
			t.Fatal(ran, err)
		}
	})
}

// A failed cleanup matters to Close only while the key it left can exist.
func TestCloseForgetsFailedCleanupAfterItsTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := memory.New(4)
		failures := 1
		m, l := manager(t, wrapped{Backend: b, release: func(ctx context.Context, key lease.Key, owner lease.Owner) (bool, error) {
			if failures--; failures >= 0 {
				return false, errOutage
			}
			return b.LeaseRelease(ctx, key, owner)
		}}, nil)
		g, ok, err := l.TryAcquire(t.Context(), "a", time.Second)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if err := g.Release(t.Context()); !errors.Is(err, errOutage) {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := m.Close(t.Context()); err != nil {
			t.Fatal("an expired key was reported", err)
		}
	})
}

// A later failure of a short lease does not replace that of a long one, whose key is
// still there.
func TestCloseReportsTheFailedCleanupThatLastsLongest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := memory.New(4)
		m, l := manager(t, wrapped{Backend: b, release: func(context.Context, lease.Key, lease.Owner) (bool, error) {
			return false, errOutage
		}}, nil)
		for _, ttl := range []time.Duration{time.Minute, time.Second} {
			g, ok, err := l.TryAcquire(t.Context(), ttl.String(), ttl)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			if err := g.Release(t.Context()); !errors.Is(err, errOutage) {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Second)
		if err := m.Close(t.Context()); !errors.Is(err, errOutage) {
			t.Fatal("a key that still exists was not reported", err)
		}
	})
}
