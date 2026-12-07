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
