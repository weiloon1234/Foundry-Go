// Package emailverification binds one-time verification to a concrete model's
// current stored email. Verifying an email never issues an authentication proof.
package emailverification

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/challenge"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// DefaultLifetime is the suggested verification-link lifetime (24 hours). New does not apply it by itself:
// pass it as the lifetime argument.
const DefaultLifetime = 24 * time.Hour

// Token is an email-verification secret retaining its model type.
type Token[M any] = challenge.Token[M, challenge.EmailVerification]

// Issued carries a committed email-verification challenge for model M.
type Issued[M any] = challenge.Issued[M, challenge.EmailVerification]

// ParseToken validates verification-token syntax without checking its stored validity.
func ParseToken[M any](raw secret.String) (Token[M], error) {
	return challenge.ParseToken[M, challenge.EmailVerification](raw)
}

// Model maps stored email state. EmailRevision must be persisted and replaced
// transactionally whenever Email changes; restoring an old address must never
// restore its old revision. MarkVerified must preserve email and revision.
// Eligible optionally replaces the provider's eligibility for this flow, for
// example when the provider only admits accounts with verified addresses.
type Model[M model.Identifiable, K any] struct {
	// Lock loads the model by key on the given transaction with a row lock and returns an unset value when none exists. It is required.
	Lock func(context.Context, *database.Tx, K) (value.Optional[M], error)
	// Email returns the model's stored email address, which the challenge is bound to. It is required.
	Email func(M) string
	// EmailRevision returns the stored revision of the email address, bound into the challenge together with it. It is required.
	EmailRevision func(M) challenge.Revision[M]
	// Verified reports whether the model's email is already verified; a verified model gets no new challenge. It is required.
	Verified func(M) bool
	// MarkVerified stores the verified state on the given transaction and returns the updated model. Complete fails when the result is not verified or its email or revision differs. It is required.
	MarkVerified func(context.Context, *database.Tx, M) (M, error)
	// Eligible, when set, replaces the provider's login eligibility for verification links, so an account
	// the provider refuses until verified can still verify. False refuses with auth.Unauthenticated; nil
	// keeps the provider's rule.
	Eligible func(context.Context, M) (bool, error)
}

// Verification owns the typed single-use email-verification flow and its model
// callbacks.
type Verification[M model.Identifiable, K any] struct {
	flow     *challenge.Flow[M, K, challenge.EmailVerification]
	model    Model[M, K]
	provider auth.ProviderName
	observer auth.Observer
}

// WithObserver reports EventVerified after each Complete whose commit is
// confirmed, including a Complete that also returns an error.
func (v *Verification[M, K]) WithObserver(observer auth.Observer) (*Verification[M, K], error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	if observer == nil {
		return nil, safeerror.NewFault(fault.Invalid, "email verification observer is nil")
	}
	if v.observer != nil {
		return nil, safeerror.NewFault(fault.Duplicate, "email verification observer already configured")
	}
	next := *v
	next.observer = observer
	return &next, nil
}

// New validates model callbacks and binds an email-verification flow to the current
// email and revision.
func New[M model.Identifiable, K any](store *challenge.Store, provider auth.Provider[M, K], binding Model[M, K], lifetime time.Duration) (*Verification[M, K], error) {
	if binding.Lock == nil || binding.Email == nil || binding.EmailRevision == nil || binding.Verified == nil || binding.MarkVerified == nil {
		return nil, safeerror.NewFault(fault.Invalid, "email verification requires model callbacks")
	}
	flow, err := challenge.New[M, K, challenge.EmailVerification](store, provider, challenge.Model[M, K]{Lock: binding.Lock, Binding: func(subject M) (challenge.Binding, error) {
		if binding.Verified(subject) {
			return challenge.Binding{}, auth.Unauthenticated.WithCause(nil)
		}
		return challenge.BindRevision(binding.EmailRevision(subject), secret.New(binding.Email(subject)))
	}, Eligible: binding.Eligible}, lifetime)
	if err != nil {
		return nil, err
	}
	return &Verification[M, K]{flow: flow, model: binding, provider: provider.Name()}, nil
}

// Validate checks that the verification flow is configured.
func (v *Verification[M, K]) Validate() error {
	if v == nil || v.flow == nil {
		return safeerror.NewFault(fault.Invalid, "email verification is not configured")
	}
	return v.flow.Validate()
}

// Issue binds the challenge to the email of the locked model. Applications deliver
// only to the issued Subject's stored email and use a uniform public response.
func (v *Verification[M, K]) Issue(ctx context.Context, reference model.Reference[M, K]) (Issued[M], error) {
	if err := v.Validate(); err != nil {
		return Issued[M]{}, err
	}
	return v.flow.Issue(ctx, reference)
}

// Complete consumes the token and marks the unchanged email verified in one
// transaction, then notifies the observer after the commit. With an error, it
// returns the model only when the error confirms the commit.
func (v *Verification[M, K]) Complete(ctx context.Context, token Token[M]) (M, error) {
	if err := v.Validate(); err != nil {
		return *new(M), err
	}
	applied := false
	verified, err := v.flow.Consume(ctx, token, func(op context.Context, tx *database.Tx, subject M) (M, error) {
		updated, err := v.model.MarkVerified(op, tx, subject)
		if err != nil {
			return *new(M), err
		}
		if !v.model.Verified(updated) || v.model.Email(updated) != v.model.Email(subject) || v.model.EmailRevision(updated) != v.model.EmailRevision(subject) {
			return *new(M), safeerror.NewFault(fault.Invalid, "email verification changed email state or returned an unverified model")
		}
		applied = true
		return updated, nil
	})
	if !applied || !sqloutcome.ConfirmedOuterCommit(err) {
		return *new(M), err
	}
	if v.observer != nil {
		if identity, err := verified.FoundryIdentity(); err == nil {
			auth.Notify(ctx, v.observer, auth.Event{Kind: auth.EventVerified, Provider: v.provider, Subject: value.Set(identity)})
		}
	}
	return verified, err
}

// Revoke removes the subject's verification challenge and reports whether one existed.
// With an error, it returns true only when the error confirms the commit.
func (v *Verification[M, K]) Revoke(ctx context.Context, reference model.Reference[M, K]) (bool, error) {
	if err := v.Validate(); err != nil {
		return false, err
	}
	return v.flow.Revoke(ctx, reference)
}

// Prune removes up to limit expired verification challenges. With an error, it
// returns the count only when the error confirms the commit.
func (v *Verification[M, K]) Prune(ctx context.Context, limit int) (uint64, error) {
	if err := v.Validate(); err != nil {
		return 0, err
	}
	return v.flow.Prune(ctx, limit)
}
