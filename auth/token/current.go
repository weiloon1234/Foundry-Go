package token

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Current returns the metadata of the token that authenticated this guard in
// the current auth scope, including its effective scopes (for example to mark
// "this device" in List results by comparing IDs). It reuses the scope's
// verification; no second lookup runs.
func (t *Tokens[M, K]) Current(ctx context.Context) (Info[M, K], error) {
	if err := t.Validate(); err != nil {
		return Info[M, K]{}, err
	}
	return auth.CurrentCredential(ctx, t.guard, t.current)
}

// CurrentProof returns a proof for the current request's model that retains the
// presented token's scope grants. Issuing a token from it can only narrow those
// grants, unlike auth.NewProof, which is unrestricted.
func (t *Tokens[M, K]) CurrentProof(ctx context.Context) (auth.Proof[M, K], error) {
	if err := t.Validate(); err != nil {
		return auth.Proof[M, K]{}, err
	}
	return auth.CurrentProof(ctx, t.provider, t.guard)
}

// Logout revokes the family of a presented access token and reports EventLogout
// when it removed one. The event names the owner of that family, which need not
// be the caller of this request, and has no Subject when the owner cannot be
// read, such as for an expired access token. With an error, it returns true and
// reports the event only when the error confirms the commit.
func (t *Tokens[M, K]) Logout(ctx context.Context, access secret.String) (bool, error) {
	owner := t.presented(ctx, access)
	removed, err := t.Revoke(ctx, access)
	if removed && t.observer != nil {
		auth.Notify(ctx, t.observer, auth.Event{Kind: auth.EventLogout, Guard: t.address.Guard, Provider: t.address.Provider, Subject: owner})
	}
	return removed, err
}

// presented reads the owner of the family an access secret names, so an observed
// logout can report it after the family is gone. It is omitted without an
// observer and when no live record can be read; revocation never depends on
// it.
func (t *Tokens[M, K]) presented(ctx context.Context, access secret.String) value.Optional[model.Identity] {
	var result value.Optional[model.Identity]
	if t == nil || t.observer == nil || t.Validate() != nil {
		return result
	}
	hash, err := HashSecret(access)
	if err != nil {
		return result
	}
	err = t.store.execute(ctx, func(op context.Context) error {
		found, err := t.lookupAccess(op, hash)
		if err != nil {
			return err
		}
		record, present := found.Get()
		if !present || !record.AccessHash.Equal(hash) {
			return nil
		}
		if _, err := t.info(record); err != nil {
			return err
		}
		result = value.Set(record.Subject)
		return nil
	})
	if err != nil {
		return value.Optional[model.Identity]{}
	}
	return result
}

// LogoutRefresh revokes the family of a presented refresh secret, for a logout
// authenticated by the refresh credential itself, such as a browser's HttpOnly
// refresh cookie: an expired access token does not prevent it. A current,
// previous or consumed refresh secret of the family revokes it, as replaying one
// would; an unknown one revokes nothing and is not an error, so logout stays
// idempotent. A malformed secret is Unauthenticated, as with Revoke. It reports
// EventLogout when it removed a family. With an error, it returns true and
// reports the event only when the error confirms the commit.
func (t *Tokens[M, K]) LogoutRefresh(ctx context.Context, refresh secret.String) (bool, error) {
	if err := t.Validate(); err != nil {
		return false, err
	}
	backend, ok := t.store.backend.(RefreshRevocationBackend)
	if !ok {
		return false, safeerror.NewFault(fault.Invalid, "token backend cannot revoke by refresh credential")
	}
	hash, err := HashSecret(refresh)
	if err != nil {
		return false, err
	}
	var subject value.Optional[model.Identity]
	err = t.store.execute(ctx, func(op context.Context) error {
		subject = value.Optional[model.Identity]{}
		var err error
		subject, err = backend.RevokeRefresh(op, t.address, hash)
		return err
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return false, err
	}
	removed := subject.IsSet()
	if removed && t.observer != nil {
		auth.Notify(ctx, t.observer, auth.Event{Kind: auth.EventLogout, Guard: t.address.Guard, Provider: t.address.Provider, Subject: subject})
	}
	return removed, err
}

// RevokeCurrent revokes the family of the token that authenticated this request
// (API logout on an authenticated route). It reports EventLogout when it
// removed the family. With an error, it returns true and reports the event only
// when the error confirms the commit.
func (t *Tokens[M, K]) RevokeCurrent(ctx context.Context) (bool, error) {
	info, err := t.Current(ctx)
	if err != nil {
		return false, err
	}
	removed, err := t.RevokeID(ctx, info.Subject(), info.ID())
	if removed {
		t.notify(ctx, auth.EventLogout, info.Subject(), 0)
	}
	return removed, err
}

// RevokeOthers revokes every other token family of the current subject in this
// guard while keeping the current one ("log out other devices"). It runs under
// the subject lock shared with issuance and reports EventOtherDevicesLoggedOut.
// With an error, it returns the count and reports the event only when the error
// confirms the commit and at least one other token family was revoked.
func (t *Tokens[M, K]) RevokeOthers(ctx context.Context) (uint64, error) {
	info, err := t.Current(ctx)
	if err != nil {
		return 0, err
	}
	backend, ok := t.store.backend.(SelectiveBackend)
	if !ok {
		return 0, safeerror.NewFault(fault.Invalid, "token backend cannot revoke other tokens")
	}
	var count uint64
	err = t.store.execute(ctx, func(op context.Context) error {
		count = 0
		identity, err := t.identity(info.Subject())
		if err != nil {
			return err
		}
		count, err = backend.RevokeOthers(op, t.address, identity, info.ID().value)
		return err
	})
	// A confirmed commit with no revoked token family is not evidence that this
	// revocation ran: the error may carry another transaction's outcome.
	if err != nil && (count == 0 || !sqloutcome.ConfirmedOuterCommit(err)) {
		return 0, err
	}
	t.notify(ctx, auth.EventOtherDevicesLoggedOut, info.Subject(), count)
	return count, err
}

// PruneExpired prunes expired token families of this guard in batches of batch
// families, stopping after a short batch or maxBatches, and reports the families
// removed. With an error, the total counts earlier completed batches and is a
// lower bound. Schedule it from the application calendar or the configured
// housekeeping schedule; the auth package does not depend on the scheduler.
func (t *Tokens[M, K]) PruneExpired(ctx context.Context, batch, maxBatches int) (uint64, error) {
	if batch < 1 || batch > MaxPruneFamilies || maxBatches < 1 {
		return 0, safeerror.NewFault(fault.Invalid, "invalid token prune bounds")
	}
	var total uint64
	for range maxBatches {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		removed, err := t.Prune(ctx, batch)
		total += removed
		if err != nil || removed < uint64(batch) {
			return total, err
		}
	}
	return total, nil
}
