// Package httplisten binds one HTTP server to its instance-owned listener.
package httplisten

import (
	"context"
	"net"
)

type listenerKey struct{}

// WithListener transfers the given listener at the server's bind point.
func WithListener(ctx context.Context, listener net.Listener) context.Context {
	return context.WithValue(ctx, listenerKey{}, listener)
}

func Listen(ctx context.Context, address string) (net.Listener, error) {
	if listener, ok := ctx.Value(listenerKey{}).(net.Listener); ok {
		return listener, nil
	}
	return (&net.ListenConfig{}).Listen(ctx, "tcp", address)
}
