package session

import (
	"fmt"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Address binds persisted credentials to one application/environment, guard,
// provider and stored model namespace. It is the explicit adapter boundary.
type Address struct {
	// Namespace is the application and environment, taken from Config.Namespace.
	Namespace keyspace.Namespace
	// Guard is the guard name given to New; a session of one guard does not authenticate another.
	Guard auth.GuardName
	// Provider is the name of the binding's model provider.
	Provider auth.ProviderName
	// Model is the stored model name of the provider; a subject identity of another model is refused.
	Model string
}

// Validate checks the namespace, guard, provider and model address components.
func (a Address) Validate() error {
	return credential.ValidateAddress(a.Namespace, string(a.Guard), string(a.Provider), a.Model)
}

// Key validates the address and returns its opaque persistence scope.
func (a Address) Key() (string, error) {
	return credential.AddressKey(a.Namespace, string(a.Guard), string(a.Provider), a.Model)
}

// SubjectKey returns the subject's opaque key within the validated address.
func (a Address) SubjectKey(identity model.Identity) (string, error) {
	scope, err := a.Key()
	if err != nil {
		return "", err
	}
	return credential.SubjectKey(scope, a.Model, identity)
}

// Record is a bounded, immutable-value adapter result. Adapters never return a
// raw secret. Public typed consumers receive Info or Issued, not these records.
type Record struct {
	// ID identifies the session. It is not a secret and stays the same across rotation.
	ID model.ID[Record]
	// Address is the namespace, guard, provider and model the session belongs to.
	Address Address
	// Subject is the stored identity of the model the session authenticates.
	Subject model.Identity
	// Hash is the digest of the session's secret; rotation replaces it.
	Hash Digest
	// Assurance is auth.Authenticated for a full session, or auth.PendingMFA while a second factor is owed.
	Assurance auth.Assurance
	// Remember reports that the session was issued with IssueOptions.Remember.
	Remember bool
	// Lifetime is the policy fixed when the session was created; a later configuration change does not alter it.
	Lifetime Lifetime
	// CreatedAt is when the session was issued; rotation keeps it.
	CreatedAt temporal.DateTime
	// LastSeenAt is the recorded activity time, which may trail the last request by up to TouchInterval. It stays
	// at CreatedAt for a session that does not slide.
	LastSeenAt temporal.DateTime
	// IdleExpiresAt is when the session ends unless activity moves it; it is never after ExpiresAt.
	IdleExpiresAt temporal.DateTime
	// ExpiresAt is the absolute expiry, CreatedAt plus Lifetime.Absolute.
	ExpiresAt temporal.DateTime
	// Device is the client IP and user agent captured at issuance, for display only; zero without request
	// attribution.
	Device auth.Device
	// ConfirmedAt is when the holder last re-entered its password (see
	// Sessions.ConfirmCurrent). It never outlives the session.
	ConfirmedAt value.Optional[temporal.DateTime] `json:",omitzero"`
	// Impersonator marks an impersonation session with its original actor.
	Impersonator value.Optional[Impersonator] `json:",omitzero"`
	// ImpersonatorHash binds an impersonation to the actor's credential at
	// Start. A zero digest on an impersonation record means no binding was
	// stored, and Impersonation.Resume refuses to return to the actor session.
	ImpersonatorHash Digest `json:"-"`
}

// Impersonator is the original actor of an impersonation session: its stored
// identity, the guard that authenticated it and that actor's own session, which
// Impersonation.Resume and Stop use to return. It is metadata, never authority.
type Impersonator struct {
	// Subject is the stored identity of the original actor.
	Subject model.Identity
	// Guard is the guard that authenticated the actor.
	Guard auth.GuardName
	// Session is the actor's own session; the impersonation ends when that session ends.
	Session model.ID[Record]
}

// Validate checks the actor identity, guard and nonzero actor session identifier.
func (i Impersonator) Validate() error {
	if err := i.Subject.Validate(); err != nil {
		return err
	}
	if i.Guard == "" || i.Session.IsZero() {
		return safeerror.NewFault(fault.Invalid, "invalid session impersonator")
	}
	return nil
}

// Format writes the label "session record" without exposing the value.
func (Record) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("session record")) }

// Validate checks address ownership, identity, assurance, lifetime consistency,
// confirmation, impersonation and device metadata.
func (r Record) Validate(address Address) error {
	if err := address.Validate(); err != nil {
		return err
	}
	if r.Address != address || r.ID.IsZero() || r.Hash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "invalid session record scope or identifier")
	}
	if _, err := address.SubjectKey(r.Subject); err != nil {
		return err
	}
	if err := r.Assurance.Validate(); err != nil {
		return err
	}
	if err := r.Lifetime.Validate(); err != nil {
		return err
	}
	if r.Assurance == auth.PendingMFA && (r.Remember || r.Lifetime.Sliding) {
		return safeerror.NewFault(fault.Invalid, "pending MFA session cannot persist or slide")
	}
	created, seen, idle, expires := r.CreatedAt.UTC(), r.LastSeenAt.UTC(), r.IdleExpiresAt.UTC(), r.ExpiresAt.UTC()
	if r.CreatedAt.IsZero() || r.LastSeenAt.IsZero() || r.IdleExpiresAt.IsZero() || r.ExpiresAt.IsZero() || seen.Before(created) || !expires.After(created) || !idle.After(seen) || idle.After(expires) || !expires.Equal(created.Add(r.Lifetime.Absolute)) || idle.After(seen.Add(r.Lifetime.Idle)) {
		return safeerror.NewFault(fault.Invalid, "invalid stored session lifetime")
	}
	if confirmed, present := r.ConfirmedAt.Get(); present && (confirmed.IsZero() || confirmed.UTC().Before(created) || r.Assurance != auth.Authenticated) {
		return safeerror.NewFault(fault.Invalid, "invalid stored session confirmation")
	}
	if impersonator, present := r.Impersonator.Get(); present {
		if err := impersonator.Validate(); err != nil {
			return err
		}
		if r.Assurance != auth.Authenticated || r.Remember || r.ConfirmedAt.IsSet() {
			return safeerror.NewFault(fault.Invalid, "invalid stored impersonation session")
		}
	} else if !r.ImpersonatorHash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "session credential binding requires an impersonator")
	}
	return r.Device.Validate()
}

// Live reports whether now is strictly before both idle and absolute expiry.
func (r Record) Live(now time.Time) bool {
	return now.Before(r.IdleExpiresAt.UTC()) && now.Before(r.ExpiresAt.UTC())
}

// TouchInterval is the minimum age of LastSeenAt before a sliding session's
// activity is written again: max(1 minute, Idle/20), but never more than half
// the idle lifetime, so a short idle window still slides for an active user.
// Skipping more frequent writes avoids a row update per request; idle expiry
// may therefore arrive up to this interval earlier than Idle after the last
// request.
func (l Lifetime) TouchInterval() time.Duration {
	return min(max(time.Minute, l.Idle/20), l.Idle/2).Truncate(time.Microsecond)
}

// NeedsTouch reports whether a live sliding session should record activity now.
func (r Record) NeedsTouch(now time.Time) bool {
	return r.Lifetime.Sliding && r.Live(now) && now.UTC().Sub(r.LastSeenAt.UTC()) >= r.Lifetime.TouchInterval()
}

// Touch keeps monotonic activity across small server clock regressions. It never
// revives an expired record and never extends beyond its original absolute limit.
func (r Record) Touch(now time.Time) (Record, bool, error) {
	if err := r.Validate(r.Address); err != nil {
		return Record{}, false, err
	}
	now = now.UTC().Truncate(time.Microsecond)
	if !r.Live(now) {
		return Record{}, false, nil
	}
	if !r.Lifetime.Sliding || !now.After(r.LastSeenAt.UTC()) {
		return r, true, nil
	}
	seen, err := temporal.NewDateTime(now)
	if err != nil {
		return Record{}, false, err
	}
	idle := now.Add(r.Lifetime.Idle)
	if idle.After(r.ExpiresAt.UTC()) {
		idle = r.ExpiresAt.UTC()
	}
	expires, err := temporal.NewDateTime(idle)
	if err != nil {
		return Record{}, false, err
	}
	r.LastSeenAt = seen
	r.IdleExpiresAt = expires
	return r, true, nil
}

// Creation contains verified identity metadata and a newly generated hash.
// Maximum is the live full-session bound and PendingMaximum the bound of the
// pending-MFA and of the impersonation class, each enforced under the subject's
// write lock for the credential's own class. Limit selects eviction or rejection
// for full sessions; a full pending or impersonation class always evicts its
// oldest. Expired rows never count.
type Creation struct {
	// ID is the identifier the stored record must take.
	ID model.ID[Record]
	// Subject is the stored identity of the model the session authenticates.
	Subject model.Identity
	// Hash is the digest of the generated secret; the adapter never receives the secret itself.
	Hash Digest
	// Assurance is auth.Authenticated for a full session or auth.PendingMFA for one awaiting a second factor.
	Assurance auth.Assurance
	// Remember marks a remember-me session; it must be false for pending-MFA and impersonation sessions.
	Remember bool
	// Lifetime sets the record's idle and absolute expiry, counted from the adapter's clock.
	Lifetime Lifetime
	// Maximum is the most live full sessions the subject may hold, from Config.MaxPerSubject.
	Maximum int
	// PendingMaximum is the cap of the pending-MFA class and of the impersonation class, from
	// Config.MaxPendingPerSubject.
	PendingMaximum int
	// Limit is what a full session at Maximum does: evict the oldest, or fail with auth.CredentialLimit.
	Limit auth.LimitPolicy
	// Device is the client metadata to store with the session.
	Device auth.Device
	// Impersonator marks an impersonation session. Impersonation sessions count
	// only against PendingMaximum, like pending MFA, so they never evict or are
	// rejected by the subject's own sessions.
	Impersonator value.Optional[Impersonator]
	// ImpersonatorHash is required for new impersonation sessions. Adapters
	// persist it in the same digest format as Hash and return it on reads.
	ImpersonatorHash Digest `json:"-"`
}

// Validate checks subject ownership, credential capacity, device, assurance and
// lifetime, including pending and impersonation restrictions.
func (c Creation) Validate(address Address) error {
	if _, err := address.SubjectKey(c.Subject); err != nil {
		return err
	}
	if c.ID.IsZero() || c.Hash.IsZero() || c.Maximum < 1 || c.PendingMaximum < 1 || c.Maximum+2*c.PendingMaximum > MaxSessions {
		return safeerror.NewFault(fault.Invalid, "invalid session creation")
	}
	if err := c.Limit.Validate(); err != nil {
		return err
	}
	if err := c.Device.Validate(); err != nil {
		return err
	}
	if err := c.Assurance.Validate(); err != nil {
		return err
	}
	if err := c.Lifetime.Validate(); err != nil {
		return err
	}
	if c.Assurance == auth.PendingMFA && (c.Remember || c.Lifetime.Sliding) {
		return safeerror.NewFault(fault.Invalid, "pending MFA session cannot persist or slide")
	}
	if impersonator, present := c.Impersonator.Get(); present {
		if err := impersonator.Validate(); err != nil {
			return err
		}
		if c.Assurance != auth.Authenticated || c.Remember {
			return safeerror.NewFault(fault.Invalid, "impersonation sessions must be fully authenticated and not remembered")
		}
		if c.ImpersonatorHash.IsZero() {
			return safeerror.NewFault(fault.Invalid, "impersonation session requires an actor credential binding")
		}
	} else if !c.ImpersonatorHash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "session credential binding requires an impersonator")
	}
	return nil
}

// At validates creation and constructs a record using now truncated to UTC
// microseconds.
func (c Creation) At(address Address, now time.Time) (Record, error) {
	if err := c.Validate(address); err != nil {
		return Record{}, err
	}
	now = now.UTC().Truncate(time.Microsecond)
	created, err := temporal.NewDateTime(now)
	if err != nil {
		return Record{}, err
	}
	idle, err := created.Add(c.Lifetime.Idle)
	if err != nil {
		return Record{}, err
	}
	expires, err := created.Add(c.Lifetime.Absolute)
	if err != nil {
		return Record{}, err
	}
	r := Record{ID: c.ID, Address: address, Subject: c.Subject, Hash: c.Hash, Assurance: c.Assurance, Remember: c.Remember, Lifetime: c.Lifetime, CreatedAt: created, LastSeenAt: created, IdleExpiresAt: idle, ExpiresAt: expires, Device: c.Device, Impersonator: c.Impersonator, ImpersonatorHash: c.ImpersonatorHash}
	return r, r.Validate(address)
}
