package lifecycle

import (
	"context"
	"sync/atomic"
)

type startCheckKey struct{}

// StartCheck asks how far a command gets. An application that receives it does
// not start.
type StartCheck struct{ reached atomic.Bool }

// WithStartCheck returns a context in which applications answer the returned
// check instead of starting.
func WithStartCheck(ctx context.Context) (context.Context, *StartCheck) {
	check := new(StartCheck)
	return context.WithValue(ctx, startCheckKey{}, check), check
}

// StartCheckFrom returns the check that ctx carries, or nil.
func StartCheckFrom(ctx context.Context) *StartCheck {
	check, _ := ctx.Value(startCheckKey{}).(*StartCheck)
	return check
}

// Reach records that a prepared application was asked to start.
func (c *StartCheck) Reach() { c.reached.Store(true) }

// Reached reports whether a prepared application was asked to start.
func (c *StartCheck) Reached() bool { return c.reached.Load() }
