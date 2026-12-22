package mfa

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Model maps stored fields and normal generated mutations to MFA. Lock reads with
// a row lock (orm.FirstLocked with orm.Lock) on the supplied transaction and
// preserves K.
// SetEnabled returns the complete updated model and must preserve identity.
// Invalidate joins tx (for example auth.Revocations.Invalidate) and revokes every
// registered credential guard. CanDisable enforces required-factor domain policy.
// Link the factors to login with PasswordLogin.WithSecondFactor(factors): an
// enrolled model then always requires MFA, whatever RequiresMFA returns.
// Callbacks must not commit, retry, send external messages or acquire other pools.
type Model[M model.Identifiable, K any] struct {
	// Lock loads the model by key on tx with a row lock; pending-login completion and RetireIn call it. It
	// is required; an unset result (no such row) refuses with auth.Unauthenticated.
	Lock func(context.Context, *database.Tx, K) (value.Optional[M], error)
	// Enabled reports the model's stored MFA flag. It is required. With PasswordLogin.WithSecondFactor, true
	// makes login require MFA.
	Enabled func(M) bool
	// SetEnabled stores the flag on tx and returns the updated model; Confirm, Disable and RetireIn call
	// it. It is required; a changed identity or a different flag in the result fails the operation.
	SetEnabled func(context.Context, *database.Tx, M, bool) (M, error)
	// AccountLabel returns the account name shown in the authenticator app, read by Enroll. It is required;
	// the label is 1 to 256 bytes of UTF-8 without colons, control characters or surrounding spaces.
	AccountLabel func(M) (string, error)
	// CanDisable reports whether policy lets this account turn MFA off; Disable returns auth.Forbidden for
	// false. It is required; RetireIn does not call it.
	CanDisable func(context.Context, M) (bool, error)
	// Invalidate revokes the account's credentials on tx after a factor is enabled, disabled or retired and
	// after recovery codes are regenerated. It is required; its error rolls the change back.
	Invalidate func(context.Context, *database.Tx, M) error
}

// Factors owns one model/provider's TOTP factor across guards. A separate typed
// MFA throttle is mandatory; never reuse the password-attempt declaration.
type Factors[M model.Identifiable, K any] struct {
	store    *Store
	provider auth.Provider[M, K]
	model    Model[M, K]
	attempts lockout.Throttle[K]
	address  Address
	observer *Observer[M, K]
}

// New validates the store, provider, model callbacks and lockout throttle and creates a
// typed factor binding.
func New[M model.Identifiable, K any](store *Store, provider auth.Provider[M, K], binding Model[M, K], attempts lockout.Throttle[K]) (*Factors[M, K], error) {
	for _, err := range []error{store.Validate(), provider.Validate(), attempts.Validate()} {
		if err != nil {
			return nil, err
		}
	}
	if binding.Lock == nil || binding.Enabled == nil || binding.SetEnabled == nil || binding.AccountLabel == nil || binding.CanDisable == nil || binding.Invalidate == nil {
		return nil, safeerror.NewFault(fault.Invalid, "MFA requires stored model state, mutation, policy and invalidation callbacks")
	}
	address := Address{Namespace: store.config.Namespace, Provider: provider.Name(), Model: provider.ModelName()}
	if err := address.Validate(); err != nil {
		return nil, err
	}
	return &Factors[M, K]{store: store, provider: provider, model: binding, attempts: attempts, address: address}, nil
}

func (f *Factors[M, K]) rotationAddress() Address {
	if f == nil {
		return Address{}
	}
	return f.address
}

// HasEnrolledFactor reports the model's stored enabled state. It implements
// auth.EnrolledFactors for PasswordLogin.WithSecondFactor and performs no I/O.
func (f *Factors[M, K]) HasEnrolledFactor(_ context.Context, subject M) (bool, error) {
	if err := f.Validate(); err != nil {
		return false, err
	}
	return f.model.Enabled(subject), nil
}

// Validate checks that the factor binding and store are configured.
func (f *Factors[M, K]) Validate() error {
	if f == nil {
		return safeerror.NewFault(fault.Invalid, "MFA factors are not configured")
	}
	return f.store.Validate()
}
func (f *Factors[M, K]) setEnabled(ctx context.Context, tx *database.Tx, current M, enabled bool) (M, error) {
	updated, err := f.model.SetEnabled(ctx, tx, current, enabled)
	if err != nil {
		return *new(M), err
	}
	before, err := current.FoundryIdentity()
	if err != nil {
		return *new(M), err
	}
	after, err := updated.FoundryIdentity()
	if err != nil {
		return *new(M), err
	}
	if before != after || f.model.Enabled(updated) != enabled {
		return *new(M), safeerror.NewFault(fault.Invalid, "MFA mutation changed identity or returned inconsistent state")
	}
	if err := f.model.Invalidate(ctx, tx, updated); err != nil {
		return *new(M), err
	}
	return updated, nil
}
