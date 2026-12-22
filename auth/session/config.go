// Package session manages opaque, revocable credentials for typed model guards.
// Persistence adapters own atomic writes; application code supplies verified
// proofs and consumes models through the ordinary auth.Guard.
package session

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// MaxLifetime is the longest Lifetime.Absolute, and so the longest Lifetime.Idle, that Validate accepts.
const MaxLifetime = 365 * 24 * time.Hour

// MaxSessions is the most sessions List returns for one subject in one guard. Config.Validate refuses
// MaxPerSubject + 2*MaxPendingPerSubject above it.
const MaxSessions = 1024

// MaxPageSize is the largest batch Prune and PruneExpired accept; a larger one is refused with fault.Invalid.
const MaxPageSize = 1024

// Lifetime fixes server-side expiry at creation. Sliding can extend idle expiry
// but never the absolute deadline. Rotation never restarts the absolute lifetime.
type Lifetime struct {
	// Idle is how long a session lasts without recorded activity: at least one millisecond, whole microseconds, at most
	// Absolute. Without Sliding, the session ends Idle after it is created.
	Idle time.Duration
	// Absolute is the total lifetime from creation, which activity and rotation never extend: at least Idle,
	// at most MaxLifetime, whole microseconds.
	Absolute time.Duration
	// Sliding lets authenticated requests move the idle expiry forward, up to the absolute expiry. Requests write
	// activity at most once per TouchInterval.
	Sliding bool
}

// Validate requires whole-microsecond durations with an idle expiry of at least
// one millisecond and an absolute expiry between idle and MaxLifetime.
func (l Lifetime) Validate() error {
	if l.Idle < time.Millisecond || l.Absolute < l.Idle || l.Absolute > MaxLifetime || l.Idle%time.Microsecond != 0 || l.Absolute%time.Microsecond != 0 {
		return safeerror.NewFault(fault.Invalid, "session lifetime requires microsecond precision, positive idle expiry and a bounded absolute expiry")
	}
	return nil
}

// Config contains store-wide resource limits and explicit credential lifetimes.
// Changing policy affects new sessions; use revocation to invalidate old sessions.
// MaxPerSubject caps a subject's live full sessions per guard; Limit selects
// whether a new login evicts the oldest (default) or is rejected with
// auth.CredentialLimit. Pending-MFA and impersonation sessions never count
// toward it: each class has its own MaxPendingPerSubject cap, and a new session
// in a full class replaces its oldest, so MaxPerSubject + 2*MaxPendingPerSubject
// must not exceed MaxSessions. Expired sessions never count toward any cap.
type Config struct {
	// Namespace is the application and environment the sessions belong to; other namespaces do not see them. With
	// application.New, a zero value becomes the application's namespace with ".auth.sessions" added to Application.
	Namespace keyspace.Namespace
	// Regular is the lifetime of sessions issued without IssueOptions.Remember. Impersonation sessions take their
	// Sliding setting from it, and at most its Idle.
	Regular Lifetime
	// Remembered is the lifetime of sessions issued with IssueOptions.Remember.
	Remembered Lifetime
	// Pending is the lifetime of pending-MFA sessions. Its Sliding must be false.
	Pending Lifetime
	// MaxPerSubject caps one subject's live full sessions in one guard: at least 1. DefaultConfig sets 32.
	MaxPerSubject int
	// MaxPendingPerSubject caps one subject's pending-MFA sessions and, separately, its impersonation sessions:
	// at least 1. A session over the cap replaces the oldest of its class. DefaultConfig sets 8.
	MaxPendingPerSubject int
	// Limit is what a full login at MaxPerSubject does: auth.EvictOldest (DefaultConfig) or auth.RejectNew.
	// An empty value is refused.
	Limit auth.LimitPolicy
	// MaxConcurrent is how many store operations run at once, from 1 to 65536; DefaultConfig sets 128. A further
	// one waits at most the shorter of Timeout and five seconds, then fails with fault.Overloaded.
	MaxConcurrent int
	// Timeout is the context deadline of each store operation, not counting the wait for a slot. It must be
	// positive; DefaultConfig sets five seconds.
	Timeout time.Duration
}

// DefaultConfig returns default regular, remembered and pending lifetimes, credential
// capacity and operation bounds.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace, Regular: Lifetime{Idle: 2 * time.Hour, Absolute: 24 * time.Hour, Sliding: true}, Remembered: Lifetime{Idle: 7 * 24 * time.Hour, Absolute: 30 * 24 * time.Hour, Sliding: true}, Pending: Lifetime{Idle: 5 * time.Minute, Absolute: 5 * time.Minute}, MaxPerSubject: 32, MaxPendingPerSubject: 8, Limit: auth.EvictOldest, MaxConcurrent: 128, Timeout: 5 * time.Second}
}

// Validate checks namespace, lifetimes, capacity and timeouts; pending-MFA sessions
// cannot slide.
func (c Config) Validate() error {
	for _, err := range []error{c.Namespace.Validate(), c.Regular.Validate(), c.Remembered.Validate(), c.Pending.Validate(), c.Limit.Validate()} {
		if err != nil {
			return err
		}
	}
	if c.MaxPerSubject < 1 || c.MaxPendingPerSubject < 1 || c.MaxPerSubject+2*c.MaxPendingPerSubject > MaxSessions || c.MaxConcurrent < 1 || c.MaxConcurrent > 65536 || c.Timeout <= 0 || c.Pending.Sliding {
		return safeerror.NewFault(fault.Invalid, "invalid session capacity, timeout or pending-MFA lifetime")
	}
	return nil
}

// IssueOptions selects persistence policy after credential verification. Pending
// MFA credentials cannot request remember-me persistence.
type IssueOptions struct {
	// Remember issues the session with Config.Remembered instead of Config.Regular, and the browser transport then
	// sets a persistent cookie. A pending-MFA proof is refused with it.
	Remember bool
}
