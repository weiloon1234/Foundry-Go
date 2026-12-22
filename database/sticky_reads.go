package database

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// WithStickyReads makes routed reads read-your-writes within a request scope:
// after a write through this DB in a context marked by StickyReads, reads that
// would use the read pool use the primary for window. Writes are Exec, primary
// Query streams, Session Exec and Query, transactions that are not read-only
// and framework autocommit statements. Without a marked context or a read pool
// the option has no effect.
func WithStickyReads(window time.Duration) Option {
	return func(settings *poolSettings) error {
		if window <= 0 {
			return safeerror.NewFault(fault.Invalid, "sticky read window must be positive")
		}
		settings.stickyWindow = window
		return nil
	}
}

type stickyKey struct{}

// stickyScope records the last write through each database in a request.
type stickyScope struct {
	mu        sync.Mutex
	lastWrite map[*DB]time.Time
}

// prune removes expired writes while the caller holds mu.
func (s *stickyScope) prune(now time.Time) {
	for db, last := range s.lastWrite {
		if now.Sub(last) >= db.stickyWindow {
			delete(s.lastWrite, db)
		}
	}
}

// StickyReads returns a context that tracks writes for read-your-writes
// routing. Use one per request (see StickyReadsHandler); a context that
// already carries a scope is returned unchanged, so nested calls share it.
func StickyReads(ctx context.Context) context.Context {
	if _, ok := ctx.Value(stickyKey{}).(*stickyScope); ok {
		return ctx
	}
	return context.WithValue(ctx, stickyKey{}, &stickyScope{})
}

// StickyReadsHandler gives every request its own StickyReads scope. Add it to
// the HTTP middleware stack of applications whose database uses
// WithStickyReads; background work may call StickyReads explicitly.
func StickyReadsHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(StickyReads(r.Context())))
	})
}

// markWrite notes a write in the request scope when stickiness is enabled.
func (db *DB) markWrite(ctx context.Context) {
	if db == nil || db.stickyWindow <= 0 || db.read == nil || ctx == nil {
		return
	}
	if scope, ok := ctx.Value(stickyKey{}).(*stickyScope); ok {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		now := time.Now()
		scope.prune(now)
		if scope.lastWrite == nil {
			scope.lastWrite = make(map[*DB]time.Time)
		}
		scope.lastWrite[db] = now
	}
}

// markOnClose returns a wrapper that marks the request scope again when a
// primary stream closes.
func (db *DB) markOnClose(ctx context.Context) func(*Rows, error) (*Rows, error) {
	return func(rows *Rows, err error) (*Rows, error) {
		if err != nil || rows == nil || db == nil || db.stickyWindow <= 0 || db.read == nil {
			return rows, err
		}
		rows.mu.Lock()
		closed := rows.closed
		if !closed {
			rows.afterClose = func() { db.markWrite(ctx) }
		}
		rows.mu.Unlock()
		if closed {
			db.markWrite(ctx)
		}
		return rows, nil
	}
}

// readsStickToPrimary reports a write in this scope within the window.
func (db *DB) readsStickToPrimary(ctx context.Context) bool {
	if db.stickyWindow <= 0 || db.read == nil {
		return false
	}
	scope, ok := ctx.Value(stickyKey{}).(*stickyScope)
	if !ok {
		return false
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	scope.prune(time.Now())
	_, written := scope.lastWrite[db]
	return written
}
