package session

import "time"

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/authscope"
	credentialcore "github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Sessions binds one stored model/provider/guard/source to a shared store. Its
// Guard is constructed once; persisted credentials cannot be rebound to a different
// guard name by extracting an unscoped strategy. Construction performs no I/O.
type Sessions[M model.Identifiable, K any] struct {
	store    *Store
	provider auth.Provider[M, K]
	address  Address
	guard    auth.Guard[M]
	current  auth.CredentialSlot[verifiedSession[M, K]]
	observer auth.Observer
}

// New validates and binds a session store, provider, guard name and credential source.
func New[M model.Identifiable, K any](store *Store, name auth.GuardName, provider auth.Provider[M, K], source auth.CredentialName) (*Sessions[M, K], error) {
	if err := store.validate(); err != nil {
		return nil, err
	}
	if err := provider.Validate(); err != nil {
		return nil, err
	}
	address := Address{Namespace: store.config.Namespace, Guard: name, Provider: provider.Name(), Model: provider.ModelName()}
	if err := address.Validate(); err != nil {
		return nil, err
	}
	sessions := &Sessions[M, K]{store: store, provider: provider, address: address, current: auth.NewCredentialSlot[verifiedSession[M, K]]()}
	// A session record holds no scope grants and verify only builds unscoped proofs.
	strategy := authscope.Unscoped(auth.DefineStrategy(source, sessions.verify))
	sessions.guard = auth.DefineGuard(name, provider, strategy)
	if err := sessions.guard.Validate(); err != nil {
		return nil, err
	}
	return sessions, nil
}

// Validate checks the session store and guard binding.
func (s *Sessions[M, K]) Validate() error {
	if s == nil {
		return safeerror.NewFault(fault.Invalid, "session binding is missing")
	}
	if err := s.store.validate(); err != nil {
		return err
	}
	return s.guard.Validate()
}

// Guard returns the session authentication guard, or an undefined guard for a nil
// binding.
func (s *Sessions[M, K]) Guard() auth.Guard[M] {
	if s == nil {
		return auth.Guard[M]{}
	}
	return s.guard
}
func (s *Sessions[M, K]) info(record Record) (Info[M, K], error) {
	if err := record.Validate(s.address); err != nil {
		return Info[M, K]{}, err
	}
	reference, err := s.provider.Parse(record.Subject)
	if err != nil {
		return Info[M, K]{}, err
	}
	return Info[M, K]{id: ID[M]{value: record.ID}, subject: reference, assurance: record.Assurance, remembered: record.Remember, created: record.CreatedAt, lastSeen: record.LastSeenAt, idleExpires: record.IdleExpiresAt, expires: record.ExpiresAt, device: record.Device, confirmed: record.ConfirmedAt, impersonator: record.Impersonator}, nil
}
func (s *Sessions[M, K]) verify(ctx context.Context, credential secret.String) (value.Optional[auth.Proof[M, K]], error) {
	hash, err := HashSecret(credential)
	if err != nil {
		return value.Optional[auth.Proof[M, K]]{}, err
	}
	var proof value.Optional[auth.Proof[M, K]]
	err = s.store.execute(ctx, func(op context.Context) error {
		found, err := s.store.backend.Lookup(op, s.address, hash, true)
		if err != nil {
			return err
		}
		record, present := found.Get()
		if !present {
			return auth.Unauthenticated.WithCause(nil)
		}
		if !record.Hash.Equal(hash) {
			return safeerror.NewFault(fault.Invalid, "session backend returned a different credential")
		}
		info, err := s.info(record)
		if err != nil {
			return err
		}
		verified, err := auth.NewProof(info.Subject(), info.Assurance())
		if err != nil {
			return err
		}
		// Handlers read this session's metadata through Current without a
		// second lookup; the attachment is scoped to this verification. An
		// impersonation session can act as its subject but never mint another
		// credential for it (auth.CurrentProof refuses it).
		current := verifiedSession[M, K]{info: info, hash: record.Hash, impersonatorHash: record.ImpersonatorHash}
		if info.Impersonated() {
			verified, err = auth.AttachImpersonatedCredential(verified, s.current, current)
		} else {
			verified, err = auth.AttachCredential(verified, s.current, current)
		}
		if err != nil {
			return err
		}
		proof = value.Set(verified)
		return nil
	})
	if err != nil {
		return value.Optional[auth.Proof[M, K]]{}, err
	}
	return proof, nil
}

// Issue persists a verified proof. This is a trusted login boundary, not password
// verification. A proof must come from a trusted authentication flow; a parsed
// client identity or request DTO must never be promoted to a proof here.
func (s *Sessions[M, K]) Issue(ctx context.Context, proof auth.Proof[M, K], options IssueOptions) (Issued[M, K], error) {
	if err := s.Validate(); err != nil {
		return Issued[M, K]{}, err
	}
	var result Issued[M, K]
	err := s.store.execute(ctx, func(op context.Context) error {
		var err error
		result, err = s.issue(op, proof, options, value.Optional[temporal.DateTime]{})
		return err
	})
	if err != nil {
		return Issued[M, K]{}, err
	}
	s.issued(ctx, result)
	return result, nil
}

// issued reports a completed full login after the backend committed it.
func (s *Sessions[M, K]) issued(ctx context.Context, result Issued[M, K]) {
	if s.observer == nil || result.info.assurance != auth.Authenticated {
		return
	}
	s.notify(ctx, auth.EventLogin, result.info, 0)
}

// notify reports an event about info's session, naming the original actor when
// the session is an impersonation.
func (s *Sessions[M, K]) notify(ctx context.Context, kind auth.EventKind, info Info[M, K], count uint64) {
	if s.observer == nil {
		return
	}
	identity, err := info.subject.Identity()
	if err != nil {
		return
	}
	event := auth.Event{Kind: kind, Guard: s.address.Guard, Provider: s.address.Provider, Subject: value.Set(identity), Count: count}
	if impersonator, present := info.impersonator.Get(); present {
		event.Impersonator = value.Set(impersonator.Subject)
	}
	auth.Notify(ctx, s.observer, event)
}

// WithObserver returns a binding sharing this guard that reports EventLogin
// for full issuance (including MFA completion), EventLogout for Logout and
// RevokeCurrent, and EventOtherDevicesLoggedOut for RevokeOthers.
func (s *Sessions[M, K]) WithObserver(observer auth.Observer) (*Sessions[M, K], error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if observer == nil {
		return nil, safeerror.NewFault(fault.Invalid, "session observer is nil")
	}
	if s.observer != nil {
		return nil, safeerror.NewFault(fault.Duplicate, "session observer already configured")
	}
	next := *s
	next.observer = observer
	return &next, nil
}

func (s *Sessions[M, K]) issue(ctx context.Context, proof auth.Proof[M, K], options IssueOptions, deadline value.Optional[temporal.DateTime]) (Issued[M, K], error) {
	return s.issueWith(ctx, proof, options, deadline, value.Optional[impersonationGrant]{})
}

// impersonationGrant marks an impersonation session and fixes its bounded lifetime.
type impersonationGrant struct {
	impersonator Impersonator
	hash         Digest
	lifetime     Lifetime
}

func (s *Sessions[M, K]) issueWith(ctx context.Context, proof auth.Proof[M, K], options IssueOptions, deadline value.Optional[temporal.DateTime], grant value.Optional[impersonationGrant]) (Issued[M, K], error) {
	if err := s.Validate(); err != nil {
		return Issued[M, K]{}, err
	}
	if deadline.IsSet() && !proof.HasIssuanceCheck() {
		return Issued[M, K]{}, safeerror.NewFault(fault.Invalid, "credential creation deadline requires a transactional proof check")
	}

	var result Issued[M, K]
	err := func(op context.Context) error {
		if _, scoped := proof.AccessScopes(); scoped {
			return safeerror.NewFault(fault.Invalid, "scoped credential proofs cannot issue unscoped sessions")
		}
		if _, err := s.provider.Parse(proof.Identity()); err != nil {
			return err
		}
		if err := proof.Assurance().Validate(); err != nil {
			return err
		}
		policy := s.store.config.Regular
		if options.Remember {
			policy = s.store.config.Remembered
		}
		if proof.Assurance() == auth.PendingMFA {
			if options.Remember {
				return safeerror.NewFault(fault.Invalid, "pending MFA cannot request remembered sessions")
			}
			policy = s.store.config.Pending
		}
		var impersonator value.Optional[Impersonator]
		var impersonatorHash Digest
		if granted, present := grant.Get(); present {
			if options.Remember || proof.Assurance() != auth.Authenticated || proof.HasIssuanceCheck() {
				return safeerror.NewFault(fault.Invalid, "impersonation sessions are fully authenticated, unchecked and never remembered")
			}
			policy, impersonator = granted.lifetime, value.Set(granted.impersonator)
			impersonatorHash = granted.hash
		}
		id, err := model.NewIDAt[Record](time.Now())
		if err != nil {
			return err
		}
		credential, hash, err := newSecret()
		if err != nil {
			return err
		}
		config := s.store.config
		request := Creation{ID: id, Subject: proof.Identity(), Hash: hash, Assurance: proof.Assurance(), Remember: options.Remember, Lifetime: policy, Maximum: config.MaxPerSubject, PendingMaximum: config.MaxPendingPerSubject, Limit: config.Limit, Device: auth.DeviceFrom(op), Impersonator: impersonator, ImpersonatorHash: impersonatorHash}
		var record Record
		if proof.HasIssuanceCheck() {
			backend, ok := s.store.backend.(CheckedBackend)
			if !ok {
				return safeerror.NewFault(fault.Invalid, "credential backend cannot enforce issuance checks")
			}
			record, err = credentialcore.CheckCreation(op, proof.CheckIssuance, func(check func(context.Context, *database.Tx) error) (Record, error) {
				if until, present := deadline.Get(); present {
					completing, ok := s.store.backend.(DeadlineBackend)
					if !ok {
						return Record{}, safeerror.NewFault(fault.Invalid, "credential backend cannot enforce a creation deadline")
					}
					return completing.CreateBefore(op, s.address, request, until, check)
				}
				return backend.CreateChecked(op, s.address, request, check)
			})
		} else {
			record, err = s.store.backend.Create(op, s.address, request)
		}
		if err != nil {
			return err
		}
		if record.ID != id || record.Subject != request.Subject || !record.Hash.Equal(hash) || record.Assurance != request.Assurance || record.Remember != request.Remember || record.Lifetime != request.Lifetime || record.Device != request.Device || record.Impersonator != request.Impersonator || !record.ImpersonatorHash.Equal(request.ImpersonatorHash) {
			return safeerror.NewFault(fault.Invalid, "session backend changed issued credential metadata")
		}
		info, err := s.info(record)
		if err != nil {
			return err
		}
		result = Issued[M, K]{info: info, secret: credential}
		return nil
	}(ctx)
	if err != nil {
		return Issued[M, K]{}, err
	}
	return result, nil
}

// Rotate atomically changes a live session's secret. The previous secret becomes
// invalid, while session ID, assurance, creation time and absolute expiry persist.
// Parallel rotations have at most one winner. Failed/uncertain writes are not retried.
func (s *Sessions[M, K]) Rotate(ctx context.Context, credential secret.String) (Issued[M, K], error) {
	if err := s.Validate(); err != nil {
		return Issued[M, K]{}, err
	}
	old, err := HashSecret(credential)
	if err != nil {
		return Issued[M, K]{}, err
	}
	var result Issued[M, K]
	err = s.store.execute(ctx, func(op context.Context) error {
		next, hash, err := newSecret()
		if err != nil {
			return err
		}
		found, err := s.store.backend.Rotate(op, s.address, old, hash)
		if err != nil {
			return err
		}
		record, present := found.Get()
		if !present {
			return auth.Unauthenticated.WithCause(nil)
		}
		if !record.Hash.Equal(hash) {
			return safeerror.NewFault(fault.Invalid, "session backend returned a different rotated credential")
		}
		info, err := s.info(record)
		if err != nil {
			return err
		}
		result = Issued[M, K]{info: info, secret: next}
		return nil
	})
	if err != nil {
		return Issued[M, K]{}, err
	}
	return result, nil
}

// Revoke hashes the credential and removes its session, reporting whether it existed.
// With an error, it returns true only when the error confirms the commit.
func (s *Sessions[M, K]) Revoke(ctx context.Context, credential secret.String) (bool, error) {
	if err := s.Validate(); err != nil {
		return false, err
	}
	hash, err := HashSecret(credential)
	if err != nil {
		return false, err
	}
	var removed bool
	err = s.store.execute(ctx, func(op context.Context) error {
		removed = false
		var err error
		removed, err = s.store.backend.Revoke(op, s.address, hash)
		return err
	})
	return removed && sqloutcome.ConfirmedOuterCommit(err), err
}

// RevokeID removes a listed session belonging to this exact subject and guard.
// The identifier is not authority; authorize the caller before choosing a subject.
// With an error, it returns true only when the error confirms the commit.
func (s *Sessions[M, K]) RevokeID(ctx context.Context, reference model.Reference[M, K], id ID[M]) (bool, error) {
	if err := s.Validate(); err != nil {
		return false, err
	}
	if id.IsZero() {
		return false, safeerror.NewFault(fault.Invalid, "session revocation requires an identifier")
	}
	var removed bool
	err := s.store.execute(ctx, func(op context.Context) error {
		removed = false
		identity, err := reference.Identity()
		if err != nil {
			return err
		}
		if _, err := s.provider.Parse(identity); err != nil {
			return err
		}
		removed, err = s.store.backend.RevokeID(op, s.address, identity, id.value)
		return err
	})
	return removed && sqloutcome.ConfirmedOuterCommit(err), err
}

// RevokeAll removes the reference's sessions after checking provider ownership.
// With an error, it returns the count only when the error confirms the commit.
func (s *Sessions[M, K]) RevokeAll(ctx context.Context, reference model.Reference[M, K]) (uint64, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	var count uint64
	err := s.store.execute(ctx, func(op context.Context) error {
		count = 0
		identity, err := reference.Identity()
		if err != nil {
			return err
		}
		if _, err := s.provider.Parse(identity); err != nil {
			return err
		}
		// The count is kept beside an error; the check below decides whether to
		// report it.
		count, err = s.store.backend.RevokeAll(op, s.address, identity)
		return err
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return count, err
}

// List returns at most MaxSessions live sessions for this model identity. It
// exposes typed metadata, never stored hashes or raw secrets. It does not itself
// authorize the calling user to inspect another user; use an ordinary policy.
func (s *Sessions[M, K]) List(ctx context.Context, reference model.Reference[M, K]) ([]Info[M, K], error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	var result []Info[M, K]
	err := s.store.execute(ctx, func(op context.Context) error {
		identity, err := reference.Identity()
		if err != nil {
			return err
		}
		if _, err := s.provider.Parse(identity); err != nil {
			return err
		}
		records, err := s.store.backend.List(op, s.address, identity, MaxSessions)
		if err != nil {
			return err
		}
		if len(records) > MaxSessions {
			return safeerror.NewFault(fault.Invalid, "session backend exceeded result limit")
		}
		result = make([]Info[M, K], len(records))
		seen := make(map[model.ID[Record]]bool, len(records))
		for i, record := range records {
			if record.Subject != identity || seen[record.ID] {
				return safeerror.NewFault(fault.Invalid, "session backend returned foreign or duplicate metadata")
			}
			seen[record.ID] = true
			result[i], err = s.info(record)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Prune removes up to limit expired sessions within this binding's address.
func (s *Sessions[M, K]) Prune(ctx context.Context, limit int) (uint64, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	if limit < 1 || limit > MaxPageSize {
		return 0, safeerror.NewFault(fault.Invalid, "invalid session prune page size")
	}
	var count uint64
	err := s.store.execute(ctx, func(op context.Context) error {
		var err error
		count, err = s.store.backend.Prune(op, s.address, limit)
		if err == nil && count > uint64(limit) {
			return safeerror.NewFault(fault.Invalid, "session backend exceeded prune limit")
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
