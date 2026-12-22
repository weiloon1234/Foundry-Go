package mfa

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// MaxRotationBatch bounds the factors examined by one ReencryptStale call.
const MaxRotationBatch = 256

// StoredCiphertext is one stored factor envelope selected for key rotation. It
// carries the opaque subject key and factor generation that bind the envelope's
// encryption context, never a model, identity or plaintext.
type StoredCiphertext struct {
	// Owner is the factor's opaque subject key; the listing is ordered by it and the rotation cursor
	// follows it.
	Owner string
	// Generation is the factor's enrollment ID; a factor enrolled again does not match it.
	Generation model.ID[Record]
	// Ciphertext is the envelope as read; ReplaceCiphertext stores the replacement only while the factor
	// holds this value.
	Ciphertext encryption.Ciphertext
}

// RotationBackend is the required password-free rotation portion of Backend.
// Implementations never load domain models. Both operations require nonempty
// scope hashes from Address.Key and borrow the slice for the call.
type RotationBackend interface {
	// StaleCiphertexts returns at most limit factors in scopes whose envelope
	// was not produced by the active key, ordered by Owner and strictly after
	// the cursor (empty starts from the beginning).
	StaleCiphertexts(ctx context.Context, scopes []string, active encryption.KeyID, after string, limit int) ([]StoredCiphertext, error)
	// ReplaceCiphertext stores next only while the factor is in scopes and
	// still has the same owner, generation and envelope.
	ReplaceCiphertext(ctx context.Context, scopes []string, stored StoredCiphertext, next encryption.Ciphertext) (bool, error)
}

// RotationBinding carries the address of a typed Factors binding for rotation.
type RotationBinding interface{ rotationAddress() Address }

// RotationCursor resumes rotation after the last examined factor. The zero
// value starts from the beginning. It is opaque and not a model reference.
type RotationCursor struct{ owner string }

// IsZero reports whether the cursor has no rotation owner.
func (c RotationCursor) IsZero() bool { return c.owner == "" }

// Rotation reports one bounded batch. Reencrypted counts committed
// replacements; Changed counts factors that changed concurrently (a later run
// re-examines them if still stale); Failed counts envelopes that could not be
// decrypted with the retained keys. Done reports that no stale factor remained
// after Next when the batch was read.
type Rotation struct {
	Reencrypted uint64
	Changed     uint64
	Failed      uint64
	Next        RotationCursor
	Done        bool
}

// ReencryptStale re-encrypts up to limit stored factors of the supplied bindings
// under the active key without any user's password or domain model. Supply the
// complete set of bindings in the store's namespace and reuse it for every batch.
// Each replacement is conditional on the factor's generation and envelope, so
// it is safe alongside logins and management. The secret, generation, replay
// step and recovery hashes are unchanged, and no credential is revoked.
// Envelopes whose key is no longer retained are reported as Failed and skipped.
// Counts committed before an error are returned with it.
func (s *Store) ReencryptStale(ctx context.Context, after RotationCursor, limit int, bindings ...RotationBinding) (Rotation, error) {
	if err := s.Validate(); err != nil {
		return Rotation{}, err
	}
	if limit < 1 || limit > MaxRotationBatch {
		return Rotation{}, safeerror.NewFault(fault.Invalid, "invalid MFA rotation batch size")
	}
	scopes, err := s.rotationScopes(bindings)
	if err != nil {
		return Rotation{}, err
	}
	result := Rotation{Next: after}
	err = s.gate.Execute(ctx, func(op context.Context) error {
		stale, err := s.backend.StaleCiphertexts(op, scopes, s.keys.ActiveID(), after.owner, limit)
		if err != nil {
			return err
		}
		if len(stale) > limit {
			return safeerror.NewFault(fault.Invalid, "MFA rotation listing exceeded its limit")
		}
		for _, item := range stale {
			if item.Owner <= result.Next.owner || item.Generation.IsZero() || item.Ciphertext.IsZero() {
				return safeerror.NewFault(fault.Invalid, "MFA rotation listing is unordered or incomplete")
			}
			result.Next = RotationCursor{owner: item.Owner}
			binding, err := factorContext(item.Owner, item.Generation)
			if err != nil {
				return err
			}
			next, err := s.keys.Reencrypt(op, binding, item.Ciphertext)
			if err != nil {
				if canceled := op.Err(); canceled != nil {
					return canceled
				}
				result.Failed++
				continue
			}
			replaced, err := s.backend.ReplaceCiphertext(op, scopes, item, next)
			if err != nil {
				return err
			}
			if replaced {
				result.Reencrypted++
			} else {
				result.Changed++
			}
		}
		result.Done = len(stale) < limit
		return nil
	})
	return result, err
}

func (s *Store) rotationScopes(bindings []RotationBinding) ([]string, error) {
	if len(bindings) == 0 {
		return nil, safeerror.NewFault(fault.Invalid, "MFA rotation requires at least one factor binding")
	}
	scopes := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		if binding == nil {
			return nil, safeerror.NewFault(fault.Invalid, "MFA rotation requires initialized factor bindings")
		}
		address := binding.rotationAddress()
		scope, err := address.Key()
		if err != nil {
			return nil, err
		}
		if address.Namespace != s.config.Namespace {
			return nil, safeerror.NewFault(fault.Invalid, "MFA rotation binding belongs to a different namespace")
		}
		scopes = append(scopes, scope)
	}
	return scopes, nil
}
