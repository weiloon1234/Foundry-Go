package schedule_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/scheduletest"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
)

// interrupted refuses the leadership to every scheduler between two moments.
type interrupted struct {
	lease.Backend
	from, till time.Time
	mu         sync.Mutex
	leadership lease.Key
}

func (b *interrupted) refuses(key lease.Key) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.leadership == (lease.Key{}) {
		// A scheduler asks for the leadership before anything else.
		b.leadership = key
	}
	now := time.Now()
	return key == b.leadership && now.After(b.from) && now.Before(b.till)
}
func (b *interrupted) LeaseAcquire(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	if b.refuses(key) {
		return false, nil
	}
	return b.Backend.LeaseAcquire(ctx, key, owner, ttl)
}
func (b *interrupted) LeaseRenew(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	if b.refuses(key) {
		return false, nil
	}
	return b.Backend.LeaseRenew(ctx, key, owner, ttl)
}

func TestSharedSchedulerCoordination(t *testing.T) {
	coordinate := func(from, till time.Duration) (took time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			backend, err := memory.New(128)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { backend.Close() })
			began := time.Now()
			scheduletest.Run(t, &interrupted{Backend: backend, from: began.Add(from), till: began.Add(till)}, keyspace.Namespace{Application: "schedule", Environment: "test"}, nil)
			took = time.Since(began)
		})
		return took
	}
	undisturbed := coordinate(0, 0)
	// The second scheduler gets its occurrences just before that run ends. Without
	// leadership at that moment it misses the first one, and the contract has to
	// offer another one.
	till := undisturbed + 300*time.Millisecond
	if took := coordinate(undisturbed-400*time.Millisecond, till); took < till {
		t.Fatal("the second scheduler missed no occurrence", undisturbed, took)
	}
}
