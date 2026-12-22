package lease_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
)

func TestForceReleaseBreaksAnyOwner(t *testing.T) {
	_, l := manager(t, nil, nil)
	g := acquire(t, l, "stuck")
	removed, err := l.ForceRelease(t.Context(), "stuck")
	if err != nil || !removed {
		t.Fatal(removed, err)
	}
	if _, ok, err := l.TryAcquire(t.Context(), "stuck", time.Second); err != nil || !ok {
		t.Fatal("forced release did not free the key", ok, err)
	}
	if err := g.Renew(t.Context()); !errors.Is(err, lease.ErrLost) {
		t.Fatal("previous owner kept ownership", err)
	}
	if removed, err := l.ForceRelease(t.Context(), "absent"); err != nil || removed {
		t.Fatal(removed, err)
	}
	type basic struct{ lease.Backend }
	raw, _ := memory.New(4)
	t.Cleanup(func() { raw.Close() })
	_, unsupported := manager(t, basic{raw}, nil)
	if _, err := unsupported.ForceRelease(t.Context(), "x"); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}

func TestExportedOwnershipRestoresInAnotherManager(t *testing.T) {
	raw, _ := memory.New(8)
	t.Cleanup(func() { raw.Close() })
	_, first := manager(t, raw, nil)
	_, second := manager(t, raw, nil)
	g, ok, err := first.TryAcquire(t.Context(), "job", time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	token, err := first.Export(g)
	if err != nil {
		t.Fatal(err)
	}
	<-g.Done()
	if !errors.Is(g.Err(), lease.ErrExported) {
		t.Fatal("exporter kept managing ownership", g.Err())
	}
	if _, ok, err := second.TryAcquire(t.Context(), "job", time.Minute); err != nil || ok {
		t.Fatal("export released the authority key", ok, err)
	}
	text, err := token.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if rendered := fmt.Sprintf(format, token); strings.Contains(rendered, string(text)) || rendered != "[lease token]" {
			t.Fatal("token secret leaked through formatting", rendered)
		}
	}
	var decoded lease.Token[string]
	if err := decoded.UnmarshalText(text); err != nil {
		t.Fatal(err)
	}
	restored, err := second.Restore(t.Context(), decoded)
	if err != nil {
		t.Fatal(err)
	}
	// Tokens are single-use: a redelivered token cannot create a second holder.
	if _, err := first.Restore(t.Context(), decoded); !errors.Is(err, lease.ErrLost) {
		t.Fatal("token restored twice", err)
	}
	if err := restored.Renew(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := restored.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Restore(t.Context(), decoded); !errors.Is(err, lease.ErrLost) {
		t.Fatal("released token restored", err)
	}
	other := lease.Define("other-family", keyspace.StringKeys[string]())
	for _, bad := range []string{"", "foundry-lease-v1.", "foundry-lease-v1.!!", string(text) + "x", "prefix" + string(text)} {
		var invalid lease.Token[string]
		if err := invalid.UnmarshalText([]byte(bad)); !errors.Is(err, fault.Invalid) {
			t.Fatal(bad, err)
		}
	}
	mgr, _ := manager(t, raw, nil)
	bound, err := other.Bind(mgr)
	if err != nil {
		t.Fatal(err)
	}
	var foreign lease.Token[string]
	_ = foreign.UnmarshalText(text)
	if _, err := bound.Restore(t.Context(), foreign); !errors.Is(err, fault.Invalid) {
		t.Fatal("token restored into another family", err)
	}
	type basic struct{ lease.Backend }
	_, unsupported := manager(t, basic{raw}, nil)
	if _, err := unsupported.Restore(t.Context(), decoded); !errors.Is(err, fault.Invalid) {
		t.Fatal("restore without owner transfer was accepted", err)
	}
}

func TestSemaphoreBoundsConcurrentHolders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _ := manager(t, nil, nil)
		semaphore, err := lease.DefineSemaphore("exports", keyspace.StringKeys[string](), 2).Bind(m)
		if err != nil {
			t.Fatal(err)
		}
		if semaphore.Slots() != 2 {
			t.Fatal(semaphore.Slots())
		}
		first, ok, err := semaphore.Acquire(t.Context(), "tenant", time.Minute, 0)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		second, ok, err := semaphore.Acquire(t.Context(), "tenant", time.Minute, 0)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, ok, err := semaphore.Acquire(t.Context(), "tenant", time.Minute, 0); err != nil || ok {
			t.Fatal("third holder admitted", ok, err)
		}
		if _, ok, err := semaphore.Acquire(t.Context(), "other-tenant", time.Minute, 0); err != nil || !ok {
			t.Fatal("independent resources share slots", ok, err)
		}
		if _, ok, err := semaphore.Acquire(t.Context(), "tenant", time.Minute, time.Second); ok || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(ok, err)
		}
		var running atomic.Int32
		done := make(chan error, 1)
		go func() {
			ran, err := semaphore.With(t.Context(), "tenant", time.Minute, time.Minute, func(context.Context) error {
				running.Add(1)
				return nil
			})
			if !ran && err == nil {
				err = errors.New("callback did not run")
			}
			done <- err
		}()
		synctest.Wait()
		if running.Load() != 0 {
			t.Fatal("With exceeded the slot bound")
		}
		if err := first.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil || running.Load() != 1 {
			t.Fatal(err, running.Load())
		}
		if err := second.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, slots := range []int{0, lease.MaxSemaphoreSlots + 1} {
			if _, err := lease.DefineSemaphore("invalid", keyspace.StringKeys[string](), slots).Bind(m); !errors.Is(err, fault.Invalid) {
				t.Fatal(slots, err)
			}
		}
	})
}

// goexitOnce is an application backend embedding a framework backend; its own
// acquisition calls runtime.Goexit once.
type goexitOnce struct {
	*memory.Backend
	fired atomic.Bool
}

func (b *goexitOnce) LeaseAcquire(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	if !b.fired.Swap(true) {
		runtime.Goexit()
	}
	return b.Backend.LeaseAcquire(ctx, key, owner, ttl)
}

// An embedding application backend stays isolated even though it inherits the
// framework marker, and a contained failure releases its admission slot.
func TestEmbeddedFrameworkBackendStaysIsolated(t *testing.T) {
	raw, _ := memory.New(4)
	t.Cleanup(func() { raw.Close() })
	backend := &goexitOnce{Backend: raw}
	_, l := manager(t, backend, func(c *lease.Config) { c.MaxActive = 1 })
	done := make(chan error, 1)
	go func() {
		_, _, err := l.TryAcquire(t.Context(), "key", time.Second)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, fault.Panicked) {
			t.Fatal("Goexit was not contained", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller goroutine exited")
	}
	g, ok, err := l.TryAcquire(t.Context(), "key", time.Second)
	if err != nil || !ok {
		t.Fatal("admission slot leaked", ok, err)
	}
	if err := g.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// countingAcquires counts acquisition commands reaching the authority.
type countingAcquires struct {
	*memory.Backend
	calls atomic.Int32
}

func (b *countingAcquires) LeaseAcquire(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	b.calls.Add(1)
	return b.Backend.LeaseAcquire(ctx, key, owner, ttl)
}

// A waiting acquisition of a full semaphore tries every slot once, then only a
// bounded random subset per poll instead of every slot on every poll.
func TestSemaphorePollsBoundedSubsets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw, _ := memory.New(256)
		t.Cleanup(func() { raw.Close() })
		backend := &countingAcquires{Backend: raw}
		m, _ := manager(t, backend, nil)
		semaphore, err := lease.DefineSemaphore("wide", keyspace.StringKeys[string](), 64).Bind(m)
		if err != nil {
			t.Fatal(err)
		}
		for range 64 {
			if _, ok, err := semaphore.Acquire(t.Context(), "resource", time.Hour, 0); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
		backend.calls.Store(0)
		wait := 20 * lease.DefaultConfig(keyspace.Namespace{}).PollInterval
		if _, ok, err := semaphore.Acquire(t.Context(), "resource", time.Hour, wait); ok || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(ok, err)
		}
		// One full pass, then at most 8 slots for each of at most ~40 jittered polls.
		if calls := backend.calls.Load(); calls < 64 || calls > 64+8*41 {
			t.Fatal("semaphore polling was not bounded", calls)
		}
	})
}

// Guide (docs/guides/leases.md:157): a waiting semaphore call polls "until the
// wait expires (context.DeadlineExceeded)". A slot that frees after the first
// probe but before the wait expires must not turn an expired wait into a
// successful acquisition or callback run.
func TestSemaphoreWaitExpiryReturnsDeadlineExceededEvenIfSlotFreedBeforeNextPoll(t *testing.T) {
	for _, variant := range []string{"acquire", "with"} {
		t.Run(variant, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				raw, _ := memory.New(16)
				t.Cleanup(func() { raw.Close() })
				m, _ := manager(t, raw, nil)
				semaphore, err := lease.DefineSemaphore("expiry", keyspace.StringKeys[string](), 1).Bind(m)
				if err != nil {
					t.Fatal(err)
				}
				holder, ok, err := semaphore.Acquire(t.Context(), "resource", time.Hour, 0)
				if err != nil || !ok {
					t.Fatal(ok, err)
				}
				wait := lease.DefaultConfig(keyspace.Namespace{}).PollInterval / 4 // shorter than half a poll interval
				go func() {
					time.Sleep(wait / 2) // after the first probe, before the wait expires
					_ = holder.Release(context.Background())
				}()
				var got bool
				var guard *lease.Guard
				var callbacks int
				if variant == "acquire" {
					guard, got, err = semaphore.Acquire(t.Context(), "resource", time.Hour, wait)
				} else {
					got, err = semaphore.With(t.Context(), "resource", time.Hour, wait, func(context.Context) error { callbacks++; return nil })
				}
				if got || guard != nil || callbacks != 0 || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expired wait succeeded: acquired=%v guard=%v callbacks=%d err=%v", got, guard != nil, callbacks, err)
				}
			})
		})
	}
}

func TestSemaphoreWaitDeadlineBoundsProbesAndPreservesAcquiredLease(t *testing.T) {
	for _, slow := range []bool{true, false} {
		for _, variant := range []string{"acquire", "with"} {
			t.Run(fmt.Sprintf("%s/slow=%t", variant, slow), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					raw, err := memory.New(16)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { raw.Close() })
					backend := &countingAcquires{Backend: raw}
					m, _ := manager(t, backend, nil)
					wait := 10 * time.Millisecond
					codec := keyspace.NewCodec(func(key string) (string, error) {
						if slow {
							time.Sleep(2 * wait)
						}
						return key, nil
					})
					sem, err := lease.DefineSemaphore("codec", codec, 1).Bind(m)
					if err != nil {
						t.Fatal(err)
					}
					assertHeldPastWait := func(ctx context.Context) error {
						time.Sleep(2 * wait)
						if err := ctx.Err(); err != nil {
							return err
						}
						other, acquired, err := sem.Acquire(t.Context(), "task", time.Second, 0)
						if other != nil {
							_ = other.Release(context.Background())
						}
						if acquired || other != nil || err != nil {
							return fmt.Errorf("slot no longer held after the wait deadline: acquired=%t err=%v", acquired, err)
						}
						return nil
					}
					var ran, invoked bool
					var guard *lease.Guard
					if variant == "with" {
						ran, err = sem.With(t.Context(), "task", time.Second, wait, func(ctx context.Context) error {
							invoked = true
							return assertHeldPastWait(ctx)
						})
					} else {
						guard, ran, err = sem.Acquire(t.Context(), "task", time.Second, wait)
						if guard != nil {
							t.Cleanup(func() { _ = guard.Release(context.Background()) })
						}
					}
					if slow {
						if ran || invoked || guard != nil || !errors.Is(err, context.DeadlineExceeded) || backend.calls.Load() != 0 {
							t.Fatalf("expired probe reached the authority: ran=%v err=%v calls=%d", ran, err, backend.calls.Load())
						}
						return
					}
					if !ran || err != nil {
						t.Fatalf("slot acquisition failed: ran=%v err=%v", ran, err)
					}
					if variant == "with" {
						if !invoked {
							t.Fatal("With returned without invoking its callback")
						}
					} else {
						if guard == nil {
							t.Fatal("Acquire returned without a guard")
						}
						if err := assertHeldPastWait(guard.Context()); err != nil {
							t.Fatal(err)
						}
					}
					if calls := backend.calls.Load(); calls != 2 {
						t.Fatalf("want an acquisition and a contention probe, got %d calls", calls)
					}
				})
			})
		}
	}
}

// Guide (docs/guides/leases.md:81): "Close ends queued waits with fault.Closed", and
// Close rejects new work and cancels owned work. A contender that is asleep between
// two semaphore probes must end with fault.Closed when the manager closes, without
// waiting out its own deadline.
func TestSemaphoreWaiterBetweenProbesEndsClosedWhenManagerCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw, _ := memory.New(16)
		t.Cleanup(func() { raw.Close() })
		m, _ := manager(t, raw, func(c *lease.Config) { c.PollInterval = time.Minute })
		semaphore, err := lease.DefineSemaphore("closing", keyspace.StringKeys[string](), 1).Bind(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := semaphore.Acquire(t.Context(), "resource", time.Hour, 0); err != nil || !ok {
			t.Fatal(ok, err)
		}
		result := make(chan error, 1)
		go func() {
			_, _, err := semaphore.Acquire(t.Context(), "resource", time.Hour, 15*time.Second)
			result <- err
		}()
		synctest.Wait() // the first probe failed and the contender sleeps until the next poll
		if err := m.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, fault.Closed) {
				t.Fatal("contender ended with the wrong error", err)
			}
		default:
			t.Fatal("a contender asleep between probes stayed blocked after Close until its own deadline")
		}
	})
}

// A backend that cannot transfer a lease refuses the export, so the holder
// keeps its guard and can still release the key.
func TestExportRequiresATransferBackend(t *testing.T) {
	type basic struct{ lease.Backend }
	raw, _ := memory.New(4)
	t.Cleanup(func() { raw.Close() })
	_, l := manager(t, basic{raw}, nil)
	g, ok, err := l.TryAcquire(t.Context(), "job", time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := l.Export(g); !errors.Is(err, fault.Invalid) {
		t.Fatal("export without owner transfer was accepted", err)
	}
	if err := g.Err(); err != nil {
		t.Fatal("refused export ended the guard", err)
	}
	if err := g.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, ok, err := l.TryAcquire(t.Context(), "job", time.Minute)
	if err != nil || !ok {
		t.Fatal("release after a refused export kept the key", ok, err)
	}
	if err := next.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A caller still waiting for its lease when the manager closes gets fault.Closed,
// so it can tell shutdown from its own cancellation.
func TestWaitingAcquireEndsClosedWhenManagerCloses(t *testing.T) {
	for _, phase := range []string{"between-polls", "command-in-flight"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				raw, _ := memory.New(4)
				t.Cleanup(func() { raw.Close() })
				backend := wrapped{Backend: raw}
				if phase == "command-in-flight" {
					backend.acquire = func(ctx context.Context, _ lease.Key, _ lease.Owner, _ time.Duration) (bool, error) {
						<-ctx.Done()
						return false, ctx.Err()
					}
				}
				m, l := manager(t, backend, func(c *lease.Config) { c.PollInterval = time.Minute })
				if phase == "between-polls" {
					if _, ok, err := l.TryAcquire(t.Context(), "resource", time.Hour); err != nil || !ok {
						t.Fatal(ok, err)
					}
				}
				result := make(chan error, 1)
				go func() {
					_, _, err := l.Acquire(t.Context(), "resource", time.Hour, 15*time.Second)
					result <- err
				}()
				synctest.Wait()
				if err := m.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := <-result; !errors.Is(err, fault.Closed) || !errors.Is(err, context.Canceled) {
					t.Fatal("waiter ended with the wrong error", err)
				}
			})
		})
	}
}

// An empty encoded resource key is refused, as for a single lease; the slot
// number must not turn it into one shared resource.
func TestSemaphoreRefusesAnEmptyResourceKey(t *testing.T) {
	m, _ := manager(t, nil, nil)
	semaphore, err := lease.DefineSemaphore("empty", keyspace.StringKeys[string](), 2).Bind(m)
	if err != nil {
		t.Fatal(err)
	}
	g, ok, err := semaphore.Acquire(t.Context(), "", time.Minute, 0)
	if g != nil || ok || !errors.Is(err, fault.Invalid) {
		t.Fatal("empty key was admitted", ok, err)
	}
	ran, err := semaphore.With(t.Context(), "", time.Minute, 0, func(context.Context) error {
		t.Error("callback ran for an empty key")
		return nil
	})
	if ran || !errors.Is(err, fault.Invalid) {
		t.Fatal("empty key was admitted", ran, err)
	}
}
