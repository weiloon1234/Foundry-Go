package httplisten

import (
	"context"
	"time"
)

// Shutdown links one plain-owning HTTP kernel to foundation's stop result.
type Shutdown struct {
	PublishFailure func(error)
	Deadline       func() time.Time
	DeadlineSet    <-chan struct{}
}

// ManagedKernel opts into early listener failure transfer. Foundation attaches
// the shutdown owner only when constructing this kernel for the HTTP role.
type ManagedKernel func(context.Context, *Shutdown) error

func (k ManagedKernel) Run(ctx context.Context) error { return k(ctx, nil) }
