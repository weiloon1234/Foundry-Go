package auth

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// EventKind identifies an authentication lifecycle transition.
type EventKind string

const (
	// EventLogin: a full (not pending-MFA) session or token was issued.
	EventLogin EventKind = "login"
	// EventLogout: a logout call revoked a presented or current session or token.
	EventLogout EventKind = "logout"
	// EventFailed: a password attempt was rejected. Subject is omitted when no
	// account matched, so the event never confirms submitted identifiers.
	EventFailed EventKind = "failed"
	// EventLockout: failed attempts started a temporary lockout.
	EventLockout EventKind = "lockout"
	// EventPasswordReset: a recovery link replaced the password.
	EventPasswordReset EventKind = "password_reset"
	// EventVerified: an email verification link was consumed.
	EventVerified EventKind = "verified"
	// EventOtherDevicesLoggedOut: every other credential of the guard was revoked
	// while the current one was kept. Count reports the revoked total.
	EventOtherDevicesLoggedOut EventKind = "other_devices_logged_out"
	// EventImpersonationStarted: Impersonator began acting as Subject.
	EventImpersonationStarted EventKind = "impersonation_started"
	// EventImpersonationStopped: the impersonation session of Subject ended
	// and Impersonator returned to its own identity.
	EventImpersonationStopped EventKind = "impersonation_stopped"
)

// Event is safe lifecycle metadata. It never contains a password, secret,
// hash, submitted login key or model snapshot. Subject is the affected stored
// identity when known; Impersonator is the original actor for impersonation
// events and for events a session binding reports with a Subject from an
// impersonated session; Request is the initiating request's trusted metadata.
type Event struct {
	// Kind is the transition that happened, one of the Event constants; switch on it in an Observer.
	Kind EventKind
	// Guard is the guard whose session or token changed. It is empty for EventFailed, EventLockout,
	// EventPasswordReset and EventVerified.
	Guard GuardName
	// Provider is the name of the model provider that the affected identity belongs to.
	Provider ProviderName
	// Subject is omitted when a password attempt matched no account, and can be omitted on EventLogout from
	// a Logout call that cannot read the owner of the revoked credential, such as an expired one.
	Subject value.Optional[model.Identity]
	// Impersonator is set on impersonation events and on events a session binding reports from an
	// impersonated session. It is omitted otherwise, including on a logout event that has no Subject.
	Impersonator value.Optional[model.Identity]
	// Request is the request id, client IP and user agent of the attribution in Notify's context, replacing
	// any value set by the caller. It is zero when that context carries none; a job context carries the
	// metadata of the origin that queued the job.
	Request attribution.Request
	// Count is the number of credentials revoked for EventOtherDevicesLoggedOut and zero for other kinds.
	Count uint64
}

// Format writes an event label without exposing event data.
func (Event) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("authentication event")) }

// Observer receives an in-process notification after the transition finished
// (after commit for persisted changes). It cannot veto or undo the change and
// is not durable delivery: for durable processing, publish an application event
// through the transactional outbox from the owning domain transaction instead.
// Observers must be fast, concurrency-safe and honor ctx.
type Observer func(context.Context, Event)

// Notify invokes observer, when present, with the request metadata from ctx.
// Panics and Goexit are contained; the observed operation's result is final.
func Notify(ctx context.Context, observer Observer, event Event) {
	if observer == nil || ctx == nil {
		return
	}
	event.Request = attribution.FromContext(ctx).Request()
	_ = callback.Isolated("authentication event observer", func() error { observer(ctx, event); return nil })
}
