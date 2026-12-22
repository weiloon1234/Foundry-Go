// Package lifecore owns the nesting bound of model callbacks and the failure
// wrapper that keeps application error text out of messages.
package lifecore

import (
	"context"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"

	"github.com/weiloon1234/Foundry-Go/fault"
)

// MaxDepth bounds nested model write and retrieval callbacks.
const MaxDepth = 32

type depthKey struct{}

// Context retains request metadata and increments the shared callback depth.
func Context(ctx context.Context) (context.Context, error) {
	depth, _ := ctx.Value(depthKey{}).(int)
	if depth >= MaxDepth {
		return nil, safeerror.NewFault(fault.Invalid, "model lifecycle nesting exceeds its depth bound; check recursive hooks")
	}
	return context.WithValue(ctx, depthKey{}, depth+1), nil
}
