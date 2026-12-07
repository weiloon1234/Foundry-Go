package database

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestStickyReadsPrunesExpiredDatabaseEntries(t *testing.T) {
	for _, access := range []string{"read", "write"} {
		t.Run(access, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := StickyReads(t.Context())
				expired := &DB{read: &readPool{}, stickyWindow: time.Second}
				recent := &DB{read: &readPool{}, stickyWindow: 2 * time.Second}
				expired.markWrite(ctx)
				recent.markWrite(ctx)
				time.Sleep(time.Second)
				if access == "read" {
					if !recent.readsStickToPrimary(ctx) {
						t.Fatal("a write inside its window lost stickiness")
					}
				} else {
					recent.markWrite(ctx)
				}
				scope := ctx.Value(stickyKey{}).(*stickyScope)
				if len(scope.lastWrite) != 1 || scope.lastWrite[recent].IsZero() {
					t.Fatal("scope retained expired database or removed a live entry")
				}
			})
		})
	}
}

// Audit 4 claim 3: "a long write never consumes its own window"
// (docs/guides/database-routing.md, Read-your-writes). A stream already closed
// when the completion hook is installed (a cancellation callback closed it as the
// driver returned) must still mark the scope.
func TestStickyReadsMarkOnCloseOfAlreadyClosedStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := StickyReads(t.Context())
		db := &DB{read: &readPool{}, stickyWindow: time.Second}
		db.markWrite(ctx)
		time.Sleep(2 * time.Second)
		if db.readsStickToPrimary(ctx) {
			t.Fatal("the start mark outlived its window")
		}
		if _, err := db.markOnClose(ctx)(&Rows{closed: true}, nil); err != nil {
			t.Fatal(err)
		}
		if !db.readsStickToPrimary(ctx) {
			t.Fatal("a stream that closed before the completion hook was installed never marked its completion")
		}
	})
}
