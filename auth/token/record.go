package token

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

func validateName(name string) error {
	if len(name) > 128 || !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return safeerror.NewFault(fault.Invalid, "invalid token display name")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return safeerror.NewFault(fault.Invalid, "invalid token display name")
		}
	}
	return nil
}
func restoreScopes[M any](names []auth.AccessScopeName) (auth.AccessScopes[M], error) {
	if len(names) > auth.MaxAccessScopes {
		return auth.AccessScopes[M]{}, safeerror.NewFault(fault.Invalid, "stored token scope capacity exceeded")
	}
	declarations := make([]auth.AccessScope[M], len(names))
	for i, name := range names {
		declarations[i] = auth.DefineAccessScope[M](name)
	}
	scopes, err := auth.NewAccessScopes(declarations...)
	if err != nil {
		return auth.AccessScopes[M]{}, err
	}
	if !slices.Equal(scopes.Names(), names) {
		return auth.AccessScopes[M]{}, safeerror.NewFault(fault.Invalid, "stored token scopes are not canonical")
	}
	return scopes, nil
}

// Record is the explicit adapter boundary for the current token generation.
// It contains no raw secret. Adapters transfer ownership of the bounded scope
// slice; typed application code receives immutable Info instead of this record.
type Record struct {
	// ID identifies the token family. It is not a secret and stays the same across refreshes.
	ID model.ID[Record]
	// Address is the namespace, guard, provider and model the token belongs to.
	Address Address
	// Subject is the stored identity of the model the token authenticates.
	Subject model.Identity
	// Name is the display label from IssueOptions.Name; it may be empty.
	Name string
	// Scopes is the stored grant in canonical order. Info.Scopes further narrows it to the binding's allowed
	// scopes.
	Scopes []auth.AccessScopeName
	// Mode is Personal, Renewable or Challenge.
	Mode Mode
	// Assurance is auth.PendingMFA for a Challenge token and auth.Authenticated otherwise.
	Assurance auth.Assurance
	// AccessHash is the digest of this generation's access secret.
	AccessHash Digest
	// RefreshHash is the digest of this generation's refresh secret; omitted unless Mode is Renewable.
	RefreshHash value.Optional[Digest]
	// Lifetime is the policy fixed at issuance; refreshes keep it.
	Lifetime Lifetime
	// RotationLimit is the number of refreshes the family allows; zero unless Mode is Renewable.
	RotationLimit uint32
	// Generation counts the refreshes before this generation, zero at issuance.
	Generation uint32
	// CreatedAt is when the family was issued.
	CreatedAt temporal.DateTime
	// IssuedAt is when this generation was issued, by issuance or by a refresh.
	IssuedAt temporal.DateTime
	// LastSeenAt is IssuedAt until Tokens.Touch records later activity; guard verification does not move it.
	LastSeenAt temporal.DateTime
	// AccessExpiresAt is when this access secret expires: IssuedAt plus Lifetime.Access, never after ExpiresAt.
	AccessExpiresAt temporal.DateTime
	// RefreshExpiresAt is when this refresh secret expires: IssuedAt plus Lifetime.RefreshIdle, never after
	// ExpiresAt. It is omitted unless Mode is Renewable.
	RefreshExpiresAt value.Optional[temporal.DateTime]
	// ExpiresAt is the family's absolute expiry, CreatedAt plus Lifetime.Absolute.
	ExpiresAt temporal.DateTime
	// Device is the client IP and user agent captured at issuance, for display only; zero without request
	// attribution.
	Device auth.Device
	// SupersededAt is set only when GraceBackend.LookupWithin returns the generation
	// immediately before the family's current one: the successor's issue time. Its access
	// secret authenticates only within Config.AccessGrace of that time.
	SupersededAt value.Optional[temporal.DateTime] `json:",omitzero"`
}

// Format writes the label "token record" without exposing the value.
func (Record) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("token record")) }

// LiveAccessWithin reports access validity, allowing a superseded generation
// only until grace after its successor was issued (never past its own expiry).
func (r Record) LiveAccessWithin(now time.Time, grace time.Duration) bool {
	if !r.LiveAccess(now) {
		return false
	}
	superseded, present := r.SupersededAt.Get()
	return !present || now.Before(superseded.UTC().Add(grace))
}
func (r Record) validateMetadata(address Address) error {
	if err := address.Validate(); err != nil {
		return err
	}
	if r.Address != address || r.ID.IsZero() || r.AccessHash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "invalid token record scope or identity")
	}
	if _, err := address.SubjectKey(r.Subject); err != nil {
		return err
	}
	if err := validateName(r.Name); err != nil {
		return err
	}
	if _, err := restoreScopes[Record](r.Scopes); err != nil {
		return err
	}
	if err := r.Lifetime.Validate(r.Mode); err != nil {
		return err
	}
	if err := r.Assurance.Validate(); err != nil {
		return err
	}
	refreshHash, hasRefresh := r.RefreshHash.Get()
	if r.Mode == Renewable {
		if r.Assurance != auth.Authenticated || !hasRefresh || refreshHash.IsZero() || refreshHash.Equal(r.AccessHash) || r.RotationLimit < 1 || r.RotationLimit > MaxRotations || r.Generation > r.RotationLimit {
			return safeerror.NewFault(fault.Invalid, "invalid renewable token metadata")
		}
	} else {
		if hasRefresh || r.Generation != 0 || r.RotationLimit != 0 {
			return safeerror.NewFault(fault.Invalid, "nonrenewable token has refresh metadata")
		}
		if r.Mode == Challenge {
			if r.Assurance != auth.PendingMFA || len(r.Scopes) != 0 {
				return safeerror.NewFault(fault.Invalid, "MFA challenge token cannot carry ordinary authority")
			}
		} else if r.Assurance != auth.Authenticated {
			return safeerror.NewFault(fault.Invalid, "personal token requires full assurance")
		}
	}
	return nil
}

// Validate checks address ownership, token metadata, device and generation lifetime
// consistency.
func (r Record) Validate(address Address) error {
	if err := r.validateMetadata(address); err != nil {
		return err
	}
	created, issued, seen, access, expires := r.CreatedAt.UTC(), r.IssuedAt.UTC(), r.LastSeenAt.UTC(), r.AccessExpiresAt.UTC(), r.ExpiresAt.UTC()
	if r.CreatedAt.IsZero() || r.IssuedAt.IsZero() || r.LastSeenAt.IsZero() || r.AccessExpiresAt.IsZero() || r.ExpiresAt.IsZero() || issued.Before(created) || seen.Before(issued) || !access.After(seen) || access.After(expires) || !expires.Equal(created.Add(r.Lifetime.Absolute)) || !access.Equal(boundedExpiry(issued, r.Lifetime.Access, expires)) {
		return safeerror.NewFault(fault.Invalid, "invalid stored token lifetime")
	}
	refreshExpiry, hasExpiry := r.RefreshExpiresAt.Get()
	if r.Mode == Renewable {
		if !hasExpiry || refreshExpiry.IsZero() || !refreshExpiry.UTC().Equal(boundedExpiry(issued, r.Lifetime.RefreshIdle, expires)) {
			return safeerror.NewFault(fault.Invalid, "invalid stored refresh expiry")
		}
	} else if hasExpiry || !issued.Equal(created) {
		return safeerror.NewFault(fault.Invalid, "nonrenewable token has refresh times")
	}
	if superseded, present := r.SupersededAt.Get(); present && (r.Mode != Renewable || superseded.UTC().Before(issued)) {
		return safeerror.NewFault(fault.Invalid, "invalid superseded token generation")
	}
	return r.Device.Validate()
}
func boundedExpiry(now time.Time, duration time.Duration, absolute time.Time) time.Time {
	expiry := now.Add(duration)
	if expiry.After(absolute) {
		return absolute
	}
	return expiry
}

// LiveAccess reports whether now is strictly before access and absolute expiry.
func (r Record) LiveAccess(now time.Time) bool {
	return now.Before(r.AccessExpiresAt.UTC()) && now.Before(r.ExpiresAt.UTC())
}

// LiveRefresh reports whether this renewable token is before both refresh and absolute
// expiry.
func (r Record) LiveRefresh(now time.Time) bool {
	expiry, present := r.RefreshExpiresAt.Get()
	return r.Mode == Renewable && present && now.Before(expiry.UTC()) && now.Before(r.ExpiresAt.UTC())
}

// Live reports whether access or refresh remains live at now.
func (r Record) Live(now time.Time) bool { return r.LiveAccess(now) || r.LiveRefresh(now) }

// Refreshed computes the successor of a current live generation. The adapter must
// first lock and re-read the family, detect consumed-token reuse, and ensure this
// record is current. False means no successor; it must never revive a dead family.
func (r Record) Refreshed(now time.Time, access, refresh Digest) (Record, bool, error) {
	if err := r.Validate(r.Address); err != nil {
		return Record{}, false, err
	}
	previous, _ := r.RefreshHash.Get()
	if access.IsZero() || refresh.IsZero() || access.Equal(refresh) || access.Equal(r.AccessHash) || access.Equal(previous) || refresh.Equal(previous) || refresh.Equal(r.AccessHash) {
		return Record{}, false, safeerror.NewFault(fault.Invalid, "refresh requires distinct new credential hashes")
	}
	now = now.UTC().Truncate(time.Microsecond)
	if !r.LiveRefresh(now) || r.Generation >= r.RotationLimit {
		return Record{}, false, nil
	}
	if now.Before(r.LastSeenAt.UTC()) {
		now = r.LastSeenAt.UTC()
	}
	next := r
	next.Scopes = slices.Clone(r.Scopes)
	next.SupersededAt = value.Optional[temporal.DateTime]{}
	next.Generation++
	next.AccessHash = access
	next.RefreshHash = value.Set(refresh)
	issued, err := temporal.NewDateTime(now)
	if err != nil {
		return Record{}, false, err
	}
	next.IssuedAt = issued
	next.LastSeenAt = issued
	accessExpiry, err := temporal.NewDateTime(boundedExpiry(now, r.Lifetime.Access, r.ExpiresAt.UTC()))
	if err != nil {
		return Record{}, false, err
	}
	refreshExpiry, err := temporal.NewDateTime(boundedExpiry(now, r.Lifetime.RefreshIdle, r.ExpiresAt.UTC()))
	if err != nil {
		return Record{}, false, err
	}
	next.AccessExpiresAt = accessExpiry
	next.RefreshExpiresAt = value.Set(refreshExpiry)
	return next, true, next.Validate(r.Address)
}

// Creation is a trusted, bounded issuance request. Backend.Create enforces
// Maximum live personal/renewable families and PendingMaximum live challenge
// families, each counting only its own kind, while holding the stable subject
// lock. Limit selects rejection or eviction for full families; a challenge at
// PendingMaximum always evicts the oldest. Expired families never count.
type Creation struct {
	// ID is the identifier the stored family must take.
	ID model.ID[Record]
	// Subject is the stored identity of the model the token authenticates.
	Subject model.Identity
	// Name is the display label: at most 128 bytes, no control characters or surrounding space; empty is allowed.
	Name string
	// Scopes is the grant to store, sorted and without duplicates; it is empty for a Challenge.
	Scopes []auth.AccessScopeName
	// Mode selects a personal token, a renewable pair or a pending-MFA challenge.
	Mode Mode
	// Assurance must be auth.PendingMFA for a Challenge and auth.Authenticated otherwise.
	Assurance auth.Assurance
	// AccessHash is the digest of the generated access secret; the adapter never receives the secret itself.
	AccessHash Digest
	// RefreshHash is the digest of the refresh secret, required for Renewable and omitted otherwise.
	RefreshHash value.Optional[Digest]
	// Lifetime sets the expiries, counted from the adapter's clock, and must be valid for Mode.
	Lifetime Lifetime
	// RotationLimit is how often the family may refresh, from Config.MaxRotations; zero unless Renewable.
	RotationLimit uint32
	// Maximum is the most live personal and renewable families the subject may hold.
	Maximum int
	// PendingMaximum is the most live challenge tokens the subject may hold.
	PendingMaximum int
	// Limit is what a full family at Maximum does: evict the oldest, or fail with auth.CredentialLimit.
	Limit auth.LimitPolicy
	// Device is the client metadata to store with the family.
	Device auth.Device
}

func (c Creation) metadata(address Address) Record {
	return Record{ID: c.ID, Address: address, Subject: c.Subject, Name: c.Name, Scopes: c.Scopes, Mode: c.Mode, Assurance: c.Assurance, AccessHash: c.AccessHash, RefreshHash: c.RefreshHash, Lifetime: c.Lifetime, RotationLimit: c.RotationLimit, Device: c.Device}
}

// Validate checks subject capacity, limit policy, device and token metadata.
func (c Creation) Validate(address Address) error {
	if c.Maximum < 1 || c.PendingMaximum < 1 || c.Maximum+c.PendingMaximum > MaxTokens {
		return safeerror.NewFault(fault.Invalid, "invalid token subject capacity")
	}
	if err := c.Limit.Validate(); err != nil {
		return err
	}
	if err := c.Device.Validate(); err != nil {
		return err
	}
	return c.metadata(address).validateMetadata(address)
}

// At validates creation and builds a record with copied scopes and UTC microsecond
// timestamps.
func (c Creation) At(address Address, now time.Time) (Record, error) {
	if err := c.Validate(address); err != nil {
		return Record{}, err
	}
	now = now.UTC().Truncate(time.Microsecond)
	created, err := temporal.NewDateTime(now)
	if err != nil {
		return Record{}, err
	}
	expires, err := created.Add(c.Lifetime.Absolute)
	if err != nil {
		return Record{}, err
	}
	access, err := created.Add(c.Lifetime.Access)
	if err != nil {
		return Record{}, err
	}
	r := c.metadata(address)
	r.Scopes = slices.Clone(c.Scopes)
	r.CreatedAt = created
	r.IssuedAt = created
	r.LastSeenAt = created
	r.AccessExpiresAt = access
	r.ExpiresAt = expires
	if c.Mode == Renewable {
		expiry, err := created.Add(c.Lifetime.RefreshIdle)
		if err != nil {
			return Record{}, err
		}
		r.RefreshExpiresAt = value.Set(expiry)
	}
	return r, r.Validate(address)
}
