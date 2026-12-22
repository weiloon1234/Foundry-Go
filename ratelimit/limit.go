// Package ratelimit supplies typed, atomic fixed-window admission decisions.
package ratelimit

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxWindow bounds live policy retention and retry durations.
const MaxWindow = 24 * time.Hour

// Limit admits Requests units per fixed Window. Each key's windows are shifted by
// its Key.WindowOffset, so many keys do not reset at the same instant. A fixed
// window permits bursts on both sides of a boundary; it is not a sliding window.
type Limit struct {
	// Requests is the number of units admitted per Window; it must be positive.
	Requests uint32
	// Window is the length of the fixed window; it must be a whole number of milliseconds from one millisecond through MaxWindow.
	Window time.Duration
}

// PerSecond declares a fixed-window capacity per second.
func PerSecond(requests uint32) Limit { return Limit{requests, time.Second} }

// PerMinute declares a fixed-window capacity per minute.
func PerMinute(requests uint32) Limit { return Limit{requests, time.Minute} }

// PerHour declares a fixed-window capacity per hour.
func PerHour(requests uint32) Limit { return Limit{requests, time.Hour} }

// Validate requires positive capacity and a whole-millisecond window between one
// millisecond and MaxWindow.
func (l Limit) Validate() error {
	if l.Requests == 0 || l.Window < time.Millisecond || l.Window > MaxWindow || l.Window%time.Millisecond != 0 {
		return safeerror.NewFault(fault.Invalid, "rate limit needs positive capacity and a whole-millisecond window between 1ms and 24h")
	}
	return nil
}

// ValidateCost checks the policy and requires cost between one and the window capacity.
func (l Limit) ValidateCost(cost uint32) error {
	if err := l.Validate(); err != nil {
		return err
	}
	if cost == 0 || cost > l.Requests {
		return safeerror.NewFault(fault.Invalid, "rate limit cost must be positive and no greater than capacity")
	}
	return nil
}

// Decision reports the authority's decision at execution time. Denials consume
// no capacity. Durations are relative to that decision, not the client clock.
// An admission or inspection error returns a zero Decision; never infer admission
// from an error. Limiter.Attempt returns the admitted Decision beside its
// callback's error.
type Decision struct {
	// Allowed reports whether the cost fits the window. A take consumes it when true; a peek consumes nothing.
	Allowed bool
	// Limit is the window capacity: the Requests of the policy used for this decision.
	Limit uint32
	// Remaining is the capacity left in the window, after an admitted take is deducted. A denial can leave it
	// above zero when the cost is larger than what is left.
	Remaining uint32
	// ResetAfter is the time until this decision's window ends: positive, in whole milliseconds and at most the
	// policy's Window.
	ResetAfter time.Duration
	// RetryAfter is zero when Allowed is true; otherwise it equals ResetAfter. After a change of window,
	// a live bucket of the old policy can outlast it, so a retry at that time is denied again.
	RetryAfter time.Duration
}

// Validate checks adapter output against the exact policy and request cost.
func (d Decision) Validate(limit Limit, cost uint32) error {
	if err := limit.ValidateCost(cost); err != nil {
		return err
	}
	if d.Limit != limit.Requests || d.Remaining > limit.Requests || d.ResetAfter <= 0 || d.ResetAfter > limit.Window || d.ResetAfter%time.Millisecond != 0 ||
		(d.Allowed && (d.RetryAfter != 0 || d.Remaining > limit.Requests-cost)) ||
		(!d.Allowed && (d.RetryAfter != d.ResetAfter || d.Remaining >= cost)) {
		return safeerror.NewFault(fault.Internal, "invalid rate limit decision")
	}
	return nil
}

// ValidatePeek checks non-consuming adapter output: Remaining is the capacity
// left now, Allowed reports whether cost fits it, and RetryAfter is zero when
// allowed or equals ResetAfter when not.
func (d Decision) ValidatePeek(limit Limit, cost uint32) error {
	if err := limit.ValidateCost(cost); err != nil {
		return err
	}
	if d.Limit != limit.Requests || d.Remaining > limit.Requests || d.ResetAfter <= 0 || d.ResetAfter > limit.Window || d.ResetAfter%time.Millisecond != 0 ||
		d.Allowed != (cost <= d.Remaining) || (d.Allowed && d.RetryAfter != 0) || (!d.Allowed && d.RetryAfter != d.ResetAfter) {
		return safeerror.NewFault(fault.Internal, "invalid rate limit inspection")
	}
	return nil
}
