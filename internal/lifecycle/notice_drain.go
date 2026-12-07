package lifecycle

import "context"

type noticeDrainKey struct{}

// WithNoticeDrain carries the application shutdown deadline for best-effort log notices.
func WithNoticeDrain(ctx, drain context.Context) context.Context {
	return context.WithValue(ctx, noticeDrainKey{}, drain)
}

// NoticeDrain returns the notice drain context or a standalone lifetime.
func NoticeDrain(ctx context.Context) context.Context {
	if drain, ok := ctx.Value(noticeDrainKey{}).(context.Context); ok {
		return drain
	}
	return context.Background()
}
