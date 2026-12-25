package lease

import (
	"context"
	rand "math/rand/v2"

	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/faultwrap"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkadapter"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// TryAcquire attempts once. Contention returns (nil,false,nil). A returned guard
// owns its finite lifetime and must be released. It renews only when Renew is called.
func (l Leases[K]) TryAcquire(ctx context.Context, key K, ttl time.Duration) (*Guard, bool, error) {
	return l.Acquire(ctx, key, ttl, 0)
}

// Acquire waits only on confirmed contention, up to wait. A zero wait tries once.
// Wait expiration returns context.DeadlineExceeded; backend uncertainty is never retried.
// The guard's context retains the original caller lifetime, not the acquisition timeout.
func (l Leases[K]) Acquire(ctx context.Context, key K, ttl, wait time.Duration) (*Guard, bool, error) {
	return l.acquireGuard(ctx, nil, key, ttl, wait)
}

func (l Leases[K]) acquireGuard(ctx, lifetime context.Context, key K, ttl, wait time.Duration) (*Guard, bool, error) {
	if err := l.begin(ctx, ttl, wait); err != nil {
		return nil, false, err
	}
	// The guard owns the admission slot once handed off. Deferred release keeps
	// the slot from leaking even if an adapter exits the goroutine.
	handedOff := false
	defer func() {
		if !handedOff {
			l.manager.end()
		}
	}()
	g, ok, err := l.acquire(ctx, lifetime, key, ttl, wait, false, l.manager.end)
	handedOff = ok
	return g, ok, err
}

// With runs an owned callback and renews the lease every third of ttl. It returns
// whether the callback ran, plus callback/loss/cleanup errors. A renewal that
// fails is tried again while the last confirmed ttl lasts, so a short outage of
// the backend does not end the work. The supplied context is canceled when that
// time ends, at once when the backend answers that the lease has another owner
// or none, and on caller cancellation; return promptly then. With always waits
// for the callback's actual exit before releasing its slot.
func (l Leases[K]) With(ctx context.Context, key K, ttl, wait time.Duration, fn func(context.Context) error) (bool, error) {
	return l.withLifetime(ctx, nil, key, ttl, wait, fn)
}

// WithLifetime is With with separate contexts for acquisition and ownership.
// Acquisition follows ctx. After handoff, the renewing lease follows lifetime
// and is released when fn returns. fn receives the owned lease context.
func (l Leases[K]) WithLifetime(ctx, lifetime context.Context, key K, ttl, wait time.Duration, fn func(context.Context) error) (bool, error) {
	if lifetime == nil {
		return false, safeerror.NewFault(fault.Invalid, "lease lifetime context is required")
	}
	return l.withLifetime(ctx, lifetime, key, ttl, wait, fn)
}

func (l Leases[K]) withLifetime(ctx, lifetime context.Context, key K, ttl, wait time.Duration, fn func(context.Context) error) (bool, error) {
	if fn == nil {
		return false, safeerror.NewFault(fault.Invalid, "lease callback is required")
	}
	return l.with(ctx, lifetime, key, ttl, wait, func(ctx context.Context, _ Proof) error { return fn(ctx) })
}
func (l Leases[K]) with(ctx, lifetime context.Context, key K, ttl, wait time.Duration, fn func(context.Context, Proof) error) (bool, error) {
	if fn == nil {
		return false, safeerror.NewFault(fault.Invalid, "lease callback is required")
	}
	if err := l.begin(ctx, ttl, wait); err != nil {
		return false, err
	}
	defer l.manager.end()
	g, ok, err := l.acquire(ctx, lifetime, key, ttl, wait, true, nil)
	if !ok {
		return false, err
	}
	ran := false
	err = callback.Isolated("lease callback", func() error {
		if err := g.Err(); err != nil {
			return err
		}
		proof, err := g.Proof()
		if err != nil {
			return err
		}
		ran = true
		return fn(g.Context(), proof)
	})
	cleanup := g.Release(context.Background())
	cause := g.Err()
	if cause == ErrReleased {
		cause = nil
	}
	return ran, safeerror.Join("operation failed", err, cause, cleanup)
}
func (l Leases[K]) begin(ctx context.Context, ttl, wait time.Duration) error {
	if l.definition == nil {
		return safeerror.NewFault(fault.Invalid, "lease handle is not initialized")
	}
	if err := l.manager.ValidateScope(ttl, wait); err != nil {
		return err
	}
	return l.manager.begin(ctx)
}
func (l Leases[K]) acquire(ctx, lifetime context.Context, key K, ttl, wait time.Duration, heartbeat bool, finish func()) (*Guard, bool, error) {
	parent, unlink := contextlink.Link(ctx, l.manager.ctx)
	handedOff := false
	defer func() {
		if !handedOff {
			unlink()
		}
	}()
	budget := wait
	if budget == 0 {
		budget = l.manager.config.OperationTimeout
	}
	attempt, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	address, err := l.address(attempt, key)
	if err != nil {
		return nil, false, l.closedWait(ctx, err)
	}
	for {
		if err := attempt.Err(); err != nil {
			return nil, false, l.closedWait(ctx, err)
		}
		owner, err := NewOwner()
		if err != nil {
			return nil, false, err
		}
		until := time.Now().Add(validity(ttl))
		command, stop := context.WithDeadline(attempt, until)
		ok, err := l.manager.command(command, func(ctx context.Context) (bool, error) {
			return l.manager.backend.LeaseAcquire(ctx, address, owner, ttl)
		})
		stop()
		if err == nil && ok && (attempt.Err() != nil || !time.Now().Before(until)) {
			err = safeerror.Join("operation failed", ErrLost, attempt.Err())
		}
		if err != nil {
			// The authority may have applied a command whose response was lost. Make one
			// owner-conditional cleanup attempt; expiry bounds any unknown remaining key.
			return nil, false, safeerror.Join("operation failed", l.closedWait(ctx, err), l.manager.releaseOwner(address, owner, ttl))
		}
		if ok {
			if lifetime != nil {
				unlink()
				parent, unlink = contextlink.Link(lifetime, l.manager.ctx)
			}
			g := newGuard(l.manager, parent, unlink, address, owner, ttl, until, heartbeat, finish)
			handedOff = true
			return g, true, nil
		}
		if wait == 0 {
			return nil, false, nil
		}
		// Jitter only confirmed contention; command failures never enter this loop.
		delay := l.manager.config.PollInterval
		delay = delay/2 + time.Duration(rand.Int64N(int64(delay-delay/2)))
		timer := time.NewTimer(delay)
		select {
		case <-attempt.Done():
			timer.Stop()
			return nil, false, l.closedWait(ctx, attempt.Err())
		case <-timer.C:
		}
	}
}

// closedWait reports an acquisition that manager shutdown cut off as
// fault.Closed and keeps the cancellation in the chain. The caller's own
// cancellation or deadline and other failures keep their class.
func (l Leases[K]) closedWait(ctx context.Context, err error) error {
	if l.manager.ctx.Err() == nil || ctx.Err() != nil || !callback.ErrorIs(err, context.Canceled) {
		return err
	}
	return safeerror.WrapFault(fault.Closed, "lease manager is closed", err)
}

// address runs the application key codec under isolation and bounds its result.
func (l Leases[K]) address(ctx context.Context, key K) (Key, error) {
	var address Key
	err := callback.Isolated("lease key codec", func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		logical, err := l.definition.codec.Encode(key)
		if err != nil {
			return err
		}
		if len(logical) > l.manager.config.MaxKeyBytes {
			return safeerror.NewFault(fault.Invalid, "lease key exceeds its limit")
		}
		address, err = NewKey(l.manager.config.Namespace, l.definition.name, logical)
		return err
	})
	return address, err
}
func (m *Manager) command(ctx context.Context, fn func(context.Context) (bool, error)) (bool, error) {
	command, cancel := context.WithTimeout(ctx, m.config.OperationTimeout)
	defer cancel()
	if err := command.Err(); err != nil {
		return false, err
	}
	var ok bool
	// Framework adapters run in place; application adapters stay isolated.
	err := frameworkadapter.Call(m.backend, "lease backend", func() error {
		if err := command.Err(); err != nil {
			return err
		}
		var err error
		ok, err = fn(command)
		return err
	})
	if err == nil {
		err = command.Err()
	}
	if err != nil {
		// Keep Overloaded/Timeout/Closed/Invalid classification of the cause.
		return false, faultwrap.Wrap("lease operation failed", err)
	}
	return ok, nil
}

// releaseOwner makes the one cleanup attempt of an owner whose lease lasts ttl.
func (m *Manager) releaseOwner(key Key, owner Owner, ttl time.Duration) error {
	_, err := m.command(context.Background(), func(ctx context.Context) (bool, error) { return m.backend.LeaseRelease(ctx, key, owner) })
	if err != nil {
		m.cleanupError(err, ttl)
	}
	return err
}
