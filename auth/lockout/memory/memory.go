// Package memory supplies an explicit single-process lockout authority. It is
// useful for tests and local applications; it is never a Redis failure fallback.
package memory

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/ratewindow"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type entry struct {
	policy                   lockout.Policy
	generation               lockout.Generation
	start, last, lockedUntil int64
	failures, revision       uint32
}

func (e entry) expiry() int64 {
	if e.lockedUntil != 0 {
		return e.lockedUntil
	}
	return e.start + e.policy.Window.Milliseconds()
}
func (e entry) decision(now int64) lockout.Decision {
	if e.lockedUntil > now {
		return lockout.Decision{Status: lockout.StatusLocked, RetryAfter: time.Duration(e.lockedUntil-now) * time.Millisecond}
	}
	return lockout.Decision{Status: lockout.StatusAllowed}
}

// Backend is a mutex-protected, bounded process-local lockout authority.
type Backend struct {
	mu       sync.Mutex
	clock    clock.Clock
	capacity int
	entries  map[lockout.Key]entry
	closed   bool
}

// New creates a bounded in-memory authority using source as its clock.
func New(maxEntries int, source clock.Clock) (*Backend, error) {
	if maxEntries < 1 || credential.IsNil(source) {
		return nil, safeerror.NewFault(fault.Invalid, "memory lockout needs bounded capacity and a clock")
	}
	return &Backend{clock: source, capacity: maxEntries, entries: make(map[lockout.Key]entry)}, nil
}

var _ lockout.Backend = (*Backend)(nil)

// run applies a complete state transition under one lock. Live entries are
// never evicted to admit a different account.
func (b *Backend) run(ctx context.Context, key lockout.Key, policy lockout.Policy, fn func(int64, entry, bool) (entry, bool, error)) error {
	if err := lockout.ValidateOperation(ctx, key, policy); err != nil {
		return err
	}
	return b.withTime(ctx, func(now int64) error {
		item, exists, err := b.readEntry(key, policy, now)
		if err != nil {
			return err
		}
		updated, keep, err := fn(now, item, exists)
		if err != nil {
			return err
		}
		if !keep {
			delete(b.entries, key)
			return nil
		}
		if !exists && len(b.entries) >= b.capacity {
			for key, item := range b.entries {
				if now >= item.expiry() {
					delete(b.entries, key)
				}
			}
			if len(b.entries) >= b.capacity {
				return safeerror.NewFault(fault.Conflict, "memory lockout capacity reached")
			}
		}
		b.entries[key] = updated
		return nil
	})
}

func (b *Backend) withTime(ctx context.Context, fn func(int64) error) error {
	if b == nil || b.clock == nil {
		return safeerror.NewFault(fault.Invalid, "memory lockout is not initialized")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return safeerror.NewFault(fault.Closed, "memory lockout is closed")
	}
	now := b.clock.Now().UnixMilli()
	if err := ctx.Err(); err != nil {
		return err
	}
	if now < 0 || now > ratewindow.MaxTimestamp-lockout.MaxDuration.Milliseconds() {
		return safeerror.NewFault(fault.Conflict, "lockout authority clock outside supported range")
	}
	return fn(now)
}

// readEntry uses the caller's authority time and requires the mutex to be held.
func (b *Backend) readEntry(key lockout.Key, policy lockout.Policy, now int64) (entry, bool, error) {
	item, exists := b.entries[key]
	if exists && now < item.last {
		return entry{}, false, safeerror.NewFault(fault.Conflict, "lockout authority clock moved backward")
	}
	if exists && now >= item.expiry() {
		exists = false
	}
	if exists && item.policy != policy {
		return entry{}, false, safeerror.NewFault(fault.Conflict, "live lockout policy differs")
	}
	return item, exists, nil
}

// LockoutBegin atomically checks the lock and returns the current snapshot for an
// allowed attempt.
func (b *Backend) LockoutBegin(ctx context.Context, key lockout.Key, policy lockout.Policy, candidate lockout.Generation) (lockout.Admission, error) {
	if err := candidate.Validate(); err != nil {
		return lockout.Admission{}, err
	}
	var result lockout.Admission
	err := b.run(ctx, key, policy, func(now int64, item entry, exists bool) (entry, bool, error) {
		if !exists {
			item = entry{policy: policy, generation: candidate, start: now, last: now}
		}
		result.Decision = item.decision(now)
		if result.Decision.Status == lockout.StatusAllowed {
			result.Snapshot = lockout.Snapshot{Generation: item.generation, Revision: item.revision}
		}
		return item, true, nil
	})
	if err != nil {
		return lockout.Admission{}, err
	}
	return result, nil
}

// LockoutFinish atomically applies an admitted outcome; stale successes cannot clear
// newer failures, and expired generations do not mutate current state.
func (b *Backend) LockoutFinish(ctx context.Context, key lockout.Key, policy lockout.Policy, snapshot lockout.Snapshot, outcome lockout.Outcome) (lockout.Decision, error) {
	if err := snapshot.Validate(); err != nil {
		return lockout.Decision{}, err
	}
	if err := outcome.Validate(); err != nil {
		return lockout.Decision{}, err
	}
	var result lockout.Decision
	err := b.run(ctx, key, policy, func(now int64, item entry, exists bool) (entry, bool, error) {
		decision, err := finishEntry(now, &item, exists, snapshot, outcome, true)
		result = decision
		return item, exists, err
	})
	if err != nil {
		return lockout.Decision{}, err
	}
	return result, nil
}

// LockoutFinishWithCeiling checks all three windows under one mutex acquisition.
func (b *Backend) LockoutFinishWithCeiling(ctx context.Context, pair, account lockout.AdmittedWindow, ceiling lockout.Key, ceilingPolicy lockout.Policy) ([3]lockout.Decision, error) {
	windows := [2]lockout.AdmittedWindow{pair, account}
	for _, window := range windows {
		if err := lockout.ValidateOperation(ctx, window.Key, window.Policy); err != nil {
			return [3]lockout.Decision{}, err
		}
		if err := window.Snapshot.Validate(); err != nil {
			return [3]lockout.Decision{}, err
		}
	}
	if err := lockout.ValidateOperation(ctx, ceiling, ceilingPolicy); err != nil {
		return [3]lockout.Decision{}, err
	}
	if pair.Key == account.Key || pair.Key == ceiling || account.Key == ceiling {
		return [3]lockout.Decision{}, safeerror.NewFault(fault.Invalid, "lockout completion requires three distinct windows")
	}
	var result [3]lockout.Decision
	err := b.withTime(ctx, func(now int64) error {
		item, exists, err := b.readEntry(ceiling, ceilingPolicy, now)
		if err != nil {
			return err
		}
		result[2].Status = lockout.StatusAllowed
		if exists {
			result[2] = item.decision(now)
		}
		clearFailures := result[2].Status == lockout.StatusAllowed
		var updated [2]entry
		var changes [2]bool
		for i, window := range windows {
			item, exists, err := b.readEntry(window.Key, window.Policy, now)
			if err != nil {
				return err
			}
			updated[i] = item
			result[i], err = finishEntry(now, &updated[i], exists, window.Snapshot, lockout.Succeeded, clearFailures)
			if err != nil {
				return err
			}
			changes[i] = updated[i].revision != item.revision
		}
		for i, window := range windows {
			if changes[i] {
				b.entries[window.Key] = updated[i]
			}
		}
		return nil
	})
	if err != nil {
		return [3]lockout.Decision{}, err
	}
	return result, nil
}

func finishEntry(now int64, item *entry, exists bool, snapshot lockout.Snapshot, outcome lockout.Outcome, writable bool) (lockout.Decision, error) {
	if !exists || item.generation != snapshot.Generation {
		return lockout.Decision{Status: lockout.StatusExpired}, nil
	}
	if snapshot.Revision > item.revision {
		return lockout.Decision{}, safeerror.NewFault(fault.Invalid, "lockout snapshot revision is ahead of authority")
	}
	result := item.decision(now)
	if !writable || result.Status == lockout.StatusLocked || outcome == lockout.Succeeded && snapshot.Revision != item.revision {
		return result, nil
	}
	if item.revision == math.MaxUint32 {
		return lockout.Decision{}, safeerror.NewFault(fault.Conflict, "lockout revision capacity reached")
	}
	item.revision++
	item.last = now
	if outcome == lockout.Succeeded {
		item.failures = 0
	} else {
		item.failures++
		if item.failures == item.policy.MaxFailures {
			item.lockedUntil = now + item.policy.LockFor.Milliseconds()
		}
	}
	result = item.decision(now)
	result.Triggered = result.Status == lockout.StatusLocked
	return result, nil
}

// LockoutReset atomically removes the key's state and reports whether it existed.
func (b *Backend) LockoutReset(ctx context.Context, key lockout.Key, policy lockout.Policy) (bool, error) {
	changed := false
	err := b.run(ctx, key, policy, func(_ int64, _ entry, exists bool) (entry, bool, error) { changed = exists; return entry{}, false, nil })
	if err != nil {
		return false, err
	}
	return changed, nil
}

// Close seals the backend and clears its retained lockout entries under its mutex.
func (b *Backend) Close() error {
	if b == nil || b.clock == nil {
		return safeerror.NewFault(fault.Invalid, "memory lockout is not initialized")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	clear(b.entries)
	return nil
}
