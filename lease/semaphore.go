package lease

import (
	"context"
	rand "math/rand/v2"

	"strconv"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// MaxSemaphoreSlots bounds the leases one semaphore resource can hold.
const MaxSemaphoreSlots = 1024

// semaphoreProbes bounds the slots a waiting acquisition tries per poll after
// its first full pass, so a busy semaphore costs a few commands per interval.
const semaphoreProbes = 8

// semaphoreSlot addresses one numbered lease of a semaphore resource.
type semaphoreSlot[K any] struct {
	key  K
	slot int
}

// SemaphoreDeclaration is a typed distributed concurrency limit: at most Slots
// holders of the same resource key at once across every process sharing the
// lease authority. Each holder owns one ordinary lease, so expiry, renewal,
// loss and cleanup follow the lease contract. Reuse one declared value.
type SemaphoreDeclaration[K any] struct {
	leases Declaration[semaphoreSlot[K]]
	slots  int
}

// DefineSemaphore declares a family limiting each resource key to slots holders.
func DefineSemaphore[K any](name Name, codec keyspace.Codec[K], slots int) SemaphoreDeclaration[K] {
	encode := keyspace.NewCodec(func(s semaphoreSlot[K]) (string, error) {
		logical, err := codec.Encode(s.key)
		if err != nil {
			return "", err
		}
		// The suffix below would hide an empty key from the address check.
		if logical == "" {
			return "", safeerror.NewFault(fault.Invalid, "invalid family or logical key")
		}
		// The numeric suffix is always last, so distinct (key, slot) pairs
		// never produce the same logical key within this family.
		return logical + "#" + strconv.Itoa(s.slot), nil
	})
	if codec.Validate() != nil {
		encode = keyspace.Codec[semaphoreSlot[K]]{}
	}
	return SemaphoreDeclaration[K]{leases: Define(name, encode), slots: slots}
}

// Name returns the semaphore lease family name.
func (d SemaphoreDeclaration[K]) Name() Name { return d.leases.Name() }

// Validate checks the slot count and underlying lease declaration.
func (d SemaphoreDeclaration[K]) Validate() error {
	if d.slots < 1 || d.slots > MaxSemaphoreSlots {
		return safeerror.NewFault(fault.Invalid, "semaphore slots must be between 1 and 1024")
	}
	return d.leases.Validate()
}

// Bind shares the manager's declaration ownership, limits and lifecycle.
func (d SemaphoreDeclaration[K]) Bind(m *Manager) (Semaphore[K], error) {
	if err := d.Validate(); err != nil {
		return Semaphore[K]{}, err
	}
	leases, err := d.leases.Bind(m)
	if err != nil {
		return Semaphore[K]{}, err
	}
	return Semaphore[K]{leases: leases, slots: d.slots}, nil
}

// Semaphore retains its declaration's concrete resource key type.
type Semaphore[K any] struct {
	leases Leases[semaphoreSlot[K]]
	slots  int
}

// Slots is the declared number of concurrent holders per resource key.
func (s Semaphore[K]) Slots() int { return s.slots }

// Acquire takes any free slot, waiting up to wait while all slots are held.
// The first attempt tries slots in random order up to the deadline (a zero
// wait allows one full pass). Each later poll tries at most 8 random slots.
// Like Leases.Acquire, the guard does not renew automatically. Exhausting a
// zero wait returns (nil, false, nil); a positive wait returns DeadlineExceeded.
func (s Semaphore[K]) Acquire(ctx context.Context, key K, ttl, wait time.Duration) (*Guard, bool, error) {
	var guard *Guard
	ok, err := s.poll(ctx, wait, func(probe context.Context, slot int) (bool, error) {
		g, ok, err := s.leases.acquireGuard(probe, ctx, semaphoreSlot[K]{key, slot}, ttl, 0)
		guard = g
		return ok, err
	})
	if err != nil || !ok {
		return nil, false, err
	}
	return guard, true, nil
}

// With runs fn while holding a slot, renewing it like Leases.With. It reports
// whether fn ran. A zero wait that finds every slot held returns (false, nil); a
// positive wait that expires returns context.DeadlineExceeded.
func (s Semaphore[K]) With(ctx context.Context, key K, ttl, wait time.Duration, fn func(context.Context) error) (bool, error) {
	if fn == nil {
		return false, safeerror.NewFault(fault.Invalid, "semaphore callback is required")
	}
	return s.poll(ctx, wait, func(probe context.Context, slot int) (bool, error) {
		return s.leases.withLifetime(probe, ctx, semaphoreSlot[K]{key, slot}, ttl, 0, fn)
	})
}

// poll tries every slot once in a random order, then after each jittered poll
// interval a bounded random subset, until one attempt succeeds, fails, or the
// wait expires.
func (s Semaphore[K]) poll(ctx context.Context, wait time.Duration, attempt func(context.Context, int) (bool, error)) (bool, error) {
	if s.leases.definition == nil {
		return false, safeerror.NewFault(fault.Invalid, "semaphore handle is not initialized")
	}
	if ctx == nil {
		return false, safeerror.NewFault(fault.Invalid, "semaphore requires a context")
	}
	if wait < 0 || wait > s.leases.manager.config.MaxWait {
		return false, safeerror.NewFault(fault.Invalid, "lease wait exceeds its bound")
	}
	deadline := time.Now().Add(wait)
	if wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	order := rand.Perm(s.slots)
	probes := len(order)
	for {
		for _, slot := range order[:probes] {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			if wait > 0 && !time.Now().Before(deadline) {
				return false, context.DeadlineExceeded
			}
			ok, err := attempt(ctx, slot)
			if err != nil || ok {
				return ok, err
			}
		}
		// Later rounds try a fresh random subset (a partial Fisher-Yates shuffle).
		probes = min(len(order), semaphoreProbes)
		for i := range probes {
			j := i + rand.IntN(len(order)-i)
			order[i], order[j] = order[j], order[i]
		}
		remaining := time.Until(deadline)
		if wait == 0 {
			return false, nil
		}
		if remaining <= 0 {
			return false, context.DeadlineExceeded
		}
		poll := s.leases.manager.config.PollInterval
		delay := poll/2 + time.Duration(rand.Int64N(int64(poll-poll/2)))
		timer := time.NewTimer(min(delay, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-s.leases.manager.ctx.Done():
			timer.Stop()
			return false, safeerror.NewFault(fault.Closed, "lease manager is closed")
		case <-timer.C:
		}
	}
}
