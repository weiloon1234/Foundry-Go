package tenantqueries_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"foundry.test/consumer/tenantqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

// Two synchronizations of one source serialize on the source row: the second
// waits for the first to commit, then sees its links. Without that lock both
// would read the old links and leave the union of their targets.
func TestConcurrentPivotSynchronizationSerializesPerSource(t *testing.T) {
	db := tenantDB(t)
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	document := seedDocument(t, db, alpha, "shared", true)
	tags := make([]tenantqueries.Tag, 0, 3)
	for _, code := range []tenantqueries.TagCode{"a", "b", "c"} {
		tag, err := orm.Insert(ctx, db, tenantqueries.Tags.Table, orm.Set(tenantqueries.Tags.Key(), code), orm.Set(tenantqueries.Tags.Name, string(code)))
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	link := tenantqueries.DocumentLinks
	draft := []orm.Assignment[tenantqueries.DocumentTag]{orm.Set(tenantqueries.DocumentTags.Weight, 1)}
	stored := func() []tenantqueries.TagCode {
		t.Helper()
		pivots, err := orm.All(ctx, db, tenantqueries.DocumentTags.Query().Where(orm.Eq(tenantqueries.DocumentTags.DocumentID, document.ID)))
		if err != nil {
			t.Fatal(err)
		}
		codes := make([]tenantqueries.TagCode, len(pivots))
		for i, pivot := range pivots {
			codes[i] = pivot.TagCode
		}
		slices.Sort(codes)
		return codes
	}
	// first runs inside a transaction that stays open until released, while
	// second starts and must block on the source lock.
	race := func(first, second func(context.Context, database.Transactor) error) {
		t.Helper()
		started, blocked, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		go func() {
			firstDone <- db.Transaction(ctx, func(tx *database.Tx) error {
				if err := first(ctx, tx); err != nil {
					return err
				}
				close(started)
				if err := waitUntilBlocking(ctx, tx); err != nil {
					return err
				}
				close(blocked)
				<-release
				return nil
			})
		}()
		select {
		case <-started:
		case err := <-firstDone:
			t.Fatal("first write failed", err)
		}
		go func() { secondDone <- second(ctx, db) }()
		select {
		case <-blocked:
		case err := <-secondDone:
			t.Fatal("second write did not wait for the first", err)
		case err := <-firstDone:
			t.Fatal("first write ended before the second blocked", err)
		}
		close(release)
		if err := <-firstDone; err != nil {
			t.Fatal(err)
		}
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := orm.Sync(ctx, db, link, document, tags[:1], draft, nil); err != nil {
		t.Fatal(err)
	}
	race(func(ctx context.Context, w database.Transactor) error {
		_, err := orm.Sync(ctx, w, link, document, tags[1:2], draft, nil)
		return err
	}, func(ctx context.Context, w database.Transactor) error {
		_, err := orm.Sync(ctx, w, link, document, tags[2:3], draft, nil)
		return err
	})
	if got := stored(); !slices.Equal(got, []tenantqueries.TagCode{"c"}) {
		t.Fatal("concurrent syncs did not serialize", got)
	}
	// Two toggles of one target cancel out instead of attaching it twice.
	race(func(ctx context.Context, w database.Transactor) error {
		_, err := orm.Toggle(ctx, w, link, document, tags[:1], draft...)
		return err
	}, func(ctx context.Context, w database.Transactor) error {
		_, err := orm.Toggle(ctx, w, link, document, tags[:1], draft...)
		return err
	})
	if got := stored(); !slices.Equal(got, []tenantqueries.TagCode{"c"}) {
		t.Fatal("concurrent toggles duplicated a link", got)
	}
}

// waitUntilBlocking returns once another backend waits on a lock that the
// transaction holds.
func waitUntilBlocking(ctx context.Context, tx *database.Tx) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		if err := database.ScanOne(ctx, tx, `SELECT EXISTS (
SELECT FROM pg_catalog.pg_locks AS waiting WHERE NOT waiting.granted
AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(waiting.pid)))`, nil, &blocked); err != nil {
			return err
		}
		if blocked {
			return nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
