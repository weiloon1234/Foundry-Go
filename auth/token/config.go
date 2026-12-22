// Package token manages model-owned personal and renewable access credentials.
// Persistence adapters own atomic refresh/reuse behavior. Guards resolve current
// models and use auth.AccessScopes as a credential ceiling, never as permissions.
package token

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// MaxLifetime is the longest Lifetime.Access, RefreshIdle or Absolute that Validate accepts.
const MaxLifetime = 365 * 24 * time.Hour

// MaxTokens is the most token families List returns for one subject in one guard. Config.Validate refuses
// MaxPerSubject + MaxPendingPerSubject above it.
const MaxTokens = 1024

// MaxRotations is the highest Config.MaxRotations: the most times one renewable family can ever refresh.
const MaxRotations = 4096

// MaxPruneFamilies is the most token families one prune batch may remove; a larger batch or limit is refused.
const MaxPruneFamilies = 1024

// MaxPrefixBytes bounds Config.Prefix.
const MaxPrefixBytes = 16

// MaxTicketLifetime and MaxFamilyTickets bound single-use handshake tickets.
const MaxTicketLifetime = 5 * time.Minute

// MaxFamilyTickets is the highest Config.MaxTicketsPerFamily that Validate accepts.
const MaxFamilyTickets = 64

// Mode distinguishes nonrenewable personal credentials, renewable pairs and
// short-lived MFA challenges. A challenge never carries ordinary access scopes.
type Mode uint8

const (
	// Personal is one access token with a fixed expiry and no refresh, issued to a full login without
	// IssueOptions.Refresh.
	Personal Mode = iota + 1
	// Renewable is an access and refresh token pair, issued when IssueOptions.Refresh is true.
	Renewable
	// Challenge is the short, scopeless token of a pending-MFA login, which CompleteMFA exchanges for a full one.
	Challenge
)

// Lifetime preserves a family's absolute expiry across every refresh. Access
// activity never extends refresh idle expiry. Only successful refresh does so.
type Lifetime struct {
	// Access is how long an access token stays valid. It must not exceed Absolute.
	Access time.Duration
	// RefreshIdle is how long a refresh token stays valid without a successful refresh. It is required for Renewable and must be zero otherwise; it must lie between Access and Absolute.
	RefreshIdle time.Duration
	// Absolute is the family's total lifetime from issuance, which refreshes never extend. It is at most MaxLifetime; Personal and Challenge require it to equal Access.
	Absolute time.Duration
}

func durationValid(d time.Duration) bool {
	return d >= time.Millisecond && d <= MaxLifetime && d%time.Microsecond == 0
}

// Validate checks access, refresh and absolute durations against the selected token
// mode.
func (l Lifetime) Validate(mode Mode) error {
	if !durationValid(l.Access) || !durationValid(l.Absolute) || l.Access > l.Absolute {
		return safeerror.NewFault(fault.Invalid, "invalid token access or absolute lifetime")
	}
	switch mode {
	case Personal:
		if l.RefreshIdle != 0 || l.Access != l.Absolute {
			return safeerror.NewFault(fault.Invalid, "personal tokens require one fixed expiry")
		}
	case Renewable:
		if !durationValid(l.RefreshIdle) || l.RefreshIdle < l.Access || l.RefreshIdle > l.Absolute {
			return safeerror.NewFault(fault.Invalid, "invalid token refresh idle lifetime")
		}
	case Challenge:
		if l.RefreshIdle != 0 || l.Access != l.Absolute || l.Absolute > 15*time.Minute {
			return safeerror.NewFault(fault.Invalid, "MFA token requires a short fixed expiry")
		}
	default:
		return safeerror.NewFault(fault.Invalid, "invalid token mode")
	}
	return nil
}

// Config bounds the store and fixes new tokens' lifetimes.
// MaxPerSubject caps a subject's live personal/renewable families per guard;
// Limit selects rejection with auth.CredentialLimit (default) or evicting the
// oldest. Pending-MFA challenge tokens only count toward MaxPendingPerSubject,
// and a new one at that cap replaces the oldest. Expired families never count.
// AccessGrace keeps a refreshed family's previous access token valid for this
// long after the refresh (never beyond its own expiry), so requests already in
// flight with it do not fail; zero disables it. Prefix is prepended to newly
// issued access, refresh and ticket secrets for secret scanning (for example "myapp_");
// secrets with or without a prefix are accepted, since only the random part is
// hashed. TicketLifetime bounds a single-use handshake ticket from IssueTicket
// (between one second and MaxTicketLifetime; zero disables tickets), and
// MaxTicketsPerFamily caps one family's unexpired tickets, dropping the oldest.
type Config struct {
	// Namespace is the application and environment the tokens belong to; other namespaces do not see them. With
	// application.New, a zero value becomes the application's namespace with ".auth.tokens" added to Application.
	Namespace keyspace.Namespace
	// Personal is the lifetime of tokens issued without refresh: Access equals Absolute and RefreshIdle is zero.
	// DefaultConfig sets 30 days.
	Personal Lifetime
	// Renewable is the lifetime of access and refresh pairs. DefaultConfig sets 15 minutes of access, 7 days of
	// refresh idle and 30 days in total.
	Renewable Lifetime
	// Challenge is the lifetime of pending-MFA tokens: Access equals Absolute, at most 15 minutes. DefaultConfig
	// sets five minutes.
	Challenge Lifetime
	// MaxPerSubject caps one subject's live personal and renewable families in one guard: at least 1.
	// DefaultConfig sets 32.
	MaxPerSubject int
	// MaxPendingPerSubject caps one subject's live challenge tokens: at least 1. One over the cap replaces the
	// oldest. DefaultConfig sets 8.
	MaxPendingPerSubject int
	// Limit is what issuance at MaxPerSubject does: auth.RejectNew (DefaultConfig) or auth.EvictOldest. An empty
	// value is refused.
	Limit auth.LimitPolicy
	// MaxRotations is how often a family can refresh, from 1 to the MaxRotations constant; the refresh after the
	// last one revokes the family. It is fixed at issuance, and DefaultConfig sets the maximum.
	MaxRotations int
	// AccessGrace is how long the previous access token keeps authenticating after a refresh, with a GraceBackend
	// such as the PostgreSQL one; zero disables it. Whole microseconds, at most Renewable.Access; default 30 seconds.
	AccessGrace time.Duration
	// Prefix is put before issued access, refresh and ticket secrets: lowercase letters, digits and underscores,
	// at most MaxPrefixBytes. Empty, the default, adds none.
	Prefix string
	// MaxConcurrent is how many store operations run at once, from 1 to 65536; DefaultConfig sets 128. A further
	// one waits at most the shorter of Timeout and five seconds, then fails with fault.Overloaded.
	MaxConcurrent int
	// Timeout is the context deadline of each store operation, not counting the wait for a slot. It must be
	// positive; DefaultConfig sets five seconds.
	Timeout time.Duration
	// TicketLifetime is how long an IssueTicket ticket stays redeemable: zero disables tickets, otherwise one
	// second to MaxTicketLifetime in whole microseconds. DefaultConfig sets 30 seconds.
	TicketLifetime time.Duration
	// MaxTicketsPerFamily caps one family's unexpired tickets, dropping the oldest: 1 to MaxFamilyTickets while
	// tickets are enabled. DefaultConfig sets 8.
	MaxTicketsPerFamily int
}

// DefaultConfig returns default token lifetimes, capacity, rotation, access-grace,
// ticket and operation bounds.
func DefaultConfig(namespace keyspace.Namespace) Config {
	return Config{Namespace: namespace,
		Personal:      Lifetime{Access: 30 * 24 * time.Hour, Absolute: 30 * 24 * time.Hour},
		Renewable:     Lifetime{Access: 15 * time.Minute, RefreshIdle: 7 * 24 * time.Hour, Absolute: 30 * 24 * time.Hour},
		Challenge:     Lifetime{Access: 5 * time.Minute, Absolute: 5 * time.Minute},
		MaxPerSubject: 32, MaxPendingPerSubject: 8, Limit: auth.RejectNew, MaxRotations: MaxRotations, AccessGrace: 30 * time.Second, MaxConcurrent: 128, Timeout: 5 * time.Second,
		TicketLifetime: 30 * time.Second, MaxTicketsPerFamily: 8}
}

// Validate checks namespace, mode lifetimes, prefix, capacity, rotations, grace, ticket
// and operation bounds.
func (c Config) Validate() error {
	for _, err := range []error{c.Namespace.Validate(), c.Personal.Validate(Personal), c.Renewable.Validate(Renewable), c.Challenge.Validate(Challenge), c.Limit.Validate(), validatePrefix(c.Prefix)} {
		if err != nil {
			return err
		}
	}
	if c.MaxPerSubject < 1 || c.MaxPendingPerSubject < 1 || c.MaxPerSubject+c.MaxPendingPerSubject > MaxTokens || c.MaxRotations < 1 || c.MaxRotations > MaxRotations || c.MaxConcurrent < 1 || c.MaxConcurrent > 65536 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid token capacity or timeout")
	}
	if c.AccessGrace < 0 || c.AccessGrace > c.Renewable.Access || c.AccessGrace%time.Microsecond != 0 {
		return safeerror.NewFault(fault.Invalid, "token access grace must be between zero and the renewable access lifetime")
	}
	if c.TicketLifetime != 0 && (c.TicketLifetime < time.Second || c.TicketLifetime > MaxTicketLifetime || c.TicketLifetime%time.Microsecond != 0 || c.MaxTicketsPerFamily < 1) || c.MaxTicketsPerFamily < 0 || c.MaxTicketsPerFamily > MaxFamilyTickets {
		return safeerror.NewFault(fault.Invalid, "invalid token ticket lifetime or capacity")
	}
	return nil
}

// validatePrefix allows lowercase letters, digits and underscores, which fit
// both bearer-token grammar and common secret-scanner patterns.
func validatePrefix(prefix string) error {
	if len(prefix) > MaxPrefixBytes {
		return safeerror.NewFault(fault.Invalid, "token prefix is too long")
	}
	for i := range len(prefix) {
		c := prefix[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return safeerror.NewFault(fault.Invalid, "token prefix allows only lowercase letters, digits and underscores")
		}
	}
	return nil
}

// IssueOptions is chosen by trusted credential verification, not mass-assigned
// from a login DTO. Requested scopes must fit this binding's declared ceiling.
// A scoped proof can only issue a subset of its own grants.
type IssueOptions[M any] struct {
	// Name is a display label for the token, at most 128 bytes of valid UTF-8 with no control characters or surrounding space.
	Name string
	// Scopes are the access scopes the token carries. They must lie within the binding's allowed scopes and, when the proof is scoped, within the proof's scopes, otherwise issuance returns auth.Forbidden; a pending-MFA proof must have none.
	Scopes auth.AccessScopes[M]
	// Refresh issues a renewable access and refresh pair instead of a personal token. A pending-MFA proof cannot set it.
	Refresh bool
}
