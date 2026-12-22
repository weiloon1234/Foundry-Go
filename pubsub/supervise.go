package pubsub

import (
	"context"
	rand "math/rand/v2"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxSuperviseBackoff bounds the delay between re-subscription attempts.
const MaxSuperviseBackoff = 10 * time.Minute

// SupervisePolicy bounds automatic re-subscription after an interruption. The
// delay starts at InitialBackoff and doubles up to MaxBackoff on each retry,
// with jitter applied to the wait. It resets to InitialBackoff only if the
// interrupted subscription delivered a payload or its lifetime through detection
// of the interruption, including any adapter cleanup before detection, was at
// least MaxBackoff. A reset based on lifetime still leaves at least MaxBackoff
// between attempts.
type SupervisePolicy struct {
	// InitialBackoff is the first retry delay; it must be positive (default 100ms). Each actual wait is a random
	// time between half the delay and the whole delay.
	InitialBackoff time.Duration
	// MaxBackoff is the largest delay, from InitialBackoff up to MaxSuperviseBackoff (default 30s). Zero is
	// refused.
	MaxBackoff time.Duration
}

// DefaultSupervisePolicy returns the default initial and maximum resubscription delays.
func DefaultSupervisePolicy() SupervisePolicy {
	return SupervisePolicy{InitialBackoff: 100 * time.Millisecond, MaxBackoff: 30 * time.Second}
}

// Validate checks positive, ordered delays within MaxSuperviseBackoff.
func (p SupervisePolicy) Validate() error {
	if p.InitialBackoff <= 0 || p.MaxBackoff < p.InitialBackoff || p.MaxBackoff > MaxSuperviseBackoff {
		return safeerror.NewFault(fault.Invalid, "invalid pub/sub supervision backoff")
	}
	return nil
}

// Gap reports one interruption when a replacement subscription becomes ready.
// Redis pub/sub is at-most-once, so payloads published during the gap may be
// lost. Attempts counts the failed subscription attempts since the interruption,
// including a failed first subscription.
type Gap struct {
	Cause    error
	Attempts int
}

// Supervise keeps one key subscribed until ctx ends, the broker closes, or a
// callback returns an error. receive handles each payload in order. After any
// terminal interruption (disconnect, overflow, undecodable payload) Supervise
// re-subscribes with backoff and calls gap once per successful re-subscription,
// before delivering anything else, so the application can reconcile
// state from its source of truth without missing a later change. Changes made
// while gap runs are queued (within Buffer limits) and delivered afterwards, so
// receive must tolerate a payload that the reconciliation already reflected.
// Invalid keys, key codec errors, cycles and contained panics in the key codec,
// receive or gap end supervision instead of retrying. A panic in a custom payload
// decoder counts as an undecodable payload and is retried. Every ErrDisconnected
// (including one during establishment) is retried. It returns ctx.Err() on
// cancellation and ErrClosed on shutdown, the only permanent adapter failure.
// Broker shutdown also ends a backoff wait.
func (t Topic[K, V]) Supervise(ctx context.Context, key K, policy SupervisePolicy, receive func(context.Context, V) error, gap func(context.Context, Gap) error) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if ctx == nil || receive == nil || gap == nil {
		return safeerror.NewFault(fault.Invalid, "pub/sub supervision needs a context, receiver and gap handler")
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	var interruption error
	attempts := 0
	delay := policy.InitialBackoff
	for {
		subscription, err := t.Subscribe(ctx, key)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !resumable(err) {
				return err
			}
			if interruption == nil {
				interruption = err
			}
			attempts++
			if err := pause(ctx, t.broker.lifetime.Done(), &delay, policy); err != nil {
				return err
			}
			continue
		}
		established := time.Now()
		delivered, err := t.supervised(ctx, subscription, &interruption, &attempts, receive, gap)
		if err == nil || ctx.Err() != nil {
			return ctx.Err()
		}
		if !interrupted(err) {
			return err
		}
		interruption = err
		subscription.state.mu.Lock()
		lifetime := subscription.state.closingAt.Sub(established)
		subscription.state.mu.Unlock()
		if delivered || lifetime >= policy.MaxBackoff {
			delay = policy.InitialBackoff
		}
		if err := pause(ctx, t.broker.lifetime.Done(), &delay, policy); err != nil {
			return err
		}
	}
}

// supervised owns one subscription until it ends. A returned error that
// interrupted reports as true is a gap; any other error ends supervision.
func (t Topic[K, V]) supervised(ctx context.Context, subscription *Subscription[V], interruption *error, attempts *int, receive func(context.Context, V) error, gap func(context.Context, Gap) error) (delivered bool, err error) {
	defer func() {
		// A closing subscription's cleanup error does not hide the outcome.
		_ = subscription.Close(context.WithoutCancel(ctx))
	}()
	if *interruption != nil {
		report := Gap{Cause: *interruption, Attempts: *attempts}
		*interruption, *attempts = nil, 0
		if err := callback.Invoke("pub/sub gap handler", func() error { return gap(ctx, report) }); err != nil {
			return false, failedHandler(err)
		}
	}
	for {
		value, err := subscription.Receive(ctx)
		if err != nil {
			return delivered, err
		}
		if err := callback.Invoke("pub/sub supervised receiver", func() error { return receive(ctx, value) }); err != nil {
			return delivered, failedHandler(err)
		}
		delivered = true
	}
}

func failedHandler(cause error) error {
	failure := handlerFailure{cause}
	message, owned := safeerror.OwnedMessage(cause)
	if !owned {
		message = failure.Error()
	}
	return safeerror.Owned(message, failure)
}

// handlerFailure marks an application callback error, which is never a gap.
type handlerFailure struct{ cause error }

// Error returns a fixed description without formatting the application error.
func (e handlerFailure) Error() string { return "pub/sub supervised handler failed" }

// Unwrap returns the application callback failure.
func (e handlerFailure) Unwrap() error { return e.cause }

// interrupted reports whether a subscription ended by losing delivery, as
// opposed to shutdown or an application handler failure.
func interrupted(err error) bool {
	if _, handler := safeerror.UnwrapOwned(err).(handlerFailure); handler {
		return false
	}
	closed := true
	failed := callback.Isolated("classify pub/sub interruption", func() error {
		closed = errorgraph.Is(err, ErrClosed)
		return nil
	})
	return failed == nil && !closed
}

// resumable reports whether a failed subscription attempt may succeed later.
// Only the explicit shutdown sentinel ErrClosed (broker or adapter closing) and
// caller-side failures (invalid key, key codec error, duplicate, cycle, panic)
// are permanent. Otherwise a disconnect is always retried, including one caused
// by a protocol anomaly or a connection that closed during establishment.
func resumable(err error) bool {
	permanent := true
	failed := callback.Isolated("classify pub/sub subscription failure", func() error {
		switch {
		case errorgraph.Is(err, ErrClosed), errorgraph.Has[keyFailure](err):
			permanent = true
		case errorgraph.Is(err, ErrDisconnected):
			permanent = false
		default:
			permanent = false
			for _, code := range []fault.Code{fault.Invalid, fault.Duplicate, fault.Cycle, fault.Panicked} {
				if errorgraph.Is(err, code) {
					permanent = true
				}
			}
		}
		return nil
	})
	return failed == nil && !permanent
}

// pause waits the current jittered delay and doubles it for the next attempt.
// It ends early on cancellation or when closed reports broker shutdown.
func pause(ctx context.Context, closed <-chan struct{}, delay *time.Duration, policy SupervisePolicy) error {
	wait := *delay/2 + time.Duration(rand.Int64N(int64(*delay-*delay/2)+1))
	*delay = min(*delay*2, policy.MaxBackoff)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-closed:
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrClosed
	case <-timer.C:
		return nil
	}
}
