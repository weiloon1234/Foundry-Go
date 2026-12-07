package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cache"
	cachepg "github.com/weiloon1234/Foundry-Go/cache/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/cachetest"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestContendedExpiryUsesCurrentTime(t *testing.T) {
	cachetest.RunContendedExpiry(t, func(t *testing.T) (cachetest.AtomicExpiryBackend, *testkit.Clock, cache.EntryKey) {
		backend, source := prepare(t)
		return backend, source, key(t, "contended")
	})
}

func TestContendedPutIsLiveWhenItReturnsAfterWaitingLongerThanItsTTL(t *testing.T) {
	db, schema := migrated(t)
	config := cachepg.DefaultConfig()
	config.Schema = schema
	b := open(t, db, config)
	k := key(t, "contended-put")
	if err := b.Put(t.Context(), k, []byte("original"), cache.Forever()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const ttl = time.Second
	put := make(chan error, 1)
	if err := db.Primary().Transaction(ctx, func(tx *database.Tx) error {
		var locked bool
		if err := database.ScanOne(ctx, tx, `SELECT true FROM "`+schema+`".foundry_cache_entries FOR UPDATE`, nil, &locked); err != nil {
			return err
		}
		go func() { put <- b.Put(ctx, k, []byte("replacement"), cache.For(ttl)) }()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var blocked bool
			if err := database.ScanOne(ctx, tx, `SELECT EXISTS (
SELECT FROM pg_catalog.pg_locks AS waiting WHERE NOT waiting.granted
AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(waiting.pid)))`, nil, &blocked); err != nil {
				return err
			}
			if blocked {
				break
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		// VALUES already evaluated the original expiry by the time Put is blocked.
		timer := time.NewTimer(2 * ttl)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-put; err != nil {
		t.Fatal(err)
	}
	data, found, err := b.Get(ctx, k)
	if err != nil || !found || string(data) != "replacement" {
		t.Fatal("a successful contended Put was already expired", string(data), found, err)
	}
}
