package mfa

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Record is the trusted storage-adapter boundary, never a transport DTO. A
// pending record has an expiry but no confirmation, replay step or recovery
// hashes. A confirmed record has no pending expiry. ID changes on reenrollment.
type Record struct {
	// ID identifies one enrollment; enrolling again produces a different ID.
	ID model.ID[Record]
	// Address is the scope the factor belongs to.
	Address Address
	// Subject identifies the enrolled model.
	Subject model.Identity
	// Ciphertext is the TOTP secret encrypted under the application key ring and bound to the subject and
	// ID, at most 512 bytes encoded.
	Ciphertext encryption.Ciphertext
	// CreatedAt is when the enrollment started, in whole microseconds.
	CreatedAt temporal.DateTime
	// PendingUntil is the confirmation deadline of an unconfirmed enrollment; it is omitted once the factor
	// is confirmed.
	PendingUntil value.Optional[temporal.DateTime]
	// ConfirmedAt is when the factor was confirmed; it is omitted while the enrollment is pending.
	ConfirmedAt value.Optional[temporal.DateTime]
	// LastStep is the last accepted 30-second TOTP step; codes up to it are refused as replays. It is
	// omitted while pending.
	LastStep value.Optional[int64]
	// RecoveryHashes are the digests of the unused recovery codes; a used code is removed. It is empty
	// while pending.
	RecoveryHashes []RecoveryHash
}

// Clone returns a record with an independent recovery-hash slice.
func (r Record) Clone() Record { r.RecoveryHashes = slices.Clone(r.RecoveryHashes); return r }

// Format writes the label "stored MFA factor" without exposing the value.
func (Record) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("stored MFA factor")) }

// LogValue returns a factor label without exposing stored secrets or metadata.
func (Record) LogValue() slog.Value { return slog.StringValue("stored MFA factor") }

// MarshalJSON encodes the redaction marker without exposing the value.
func (Record) MarshalJSON() ([]byte, error) { return json.Marshal(secret.Redacted) }

// Validate checks address and subject ownership, encrypted data and pending or
// confirmed factor invariants.
func (r Record) Validate(address Address, subject model.Identity) error {
	if _, err := address.SubjectKey(subject); err != nil {
		return err
	}
	if r.Address != address || r.Subject != subject || r.ID.IsZero() || r.Ciphertext.IsZero() || len(r.Ciphertext.Encoded()) > 512 || !validInstant(r.CreatedAt) {
		return safeerror.NewFault(fault.Invalid, "invalid stored MFA factor")
	}
	pending, isPending := r.PendingUntil.Get()
	confirmed, isConfirmed := r.ConfirmedAt.Get()
	step, used := r.LastStep.Get()
	if isPending == isConfirmed {
		return safeerror.NewFault(fault.Invalid, "MFA factor must be pending or confirmed")
	}
	if isPending {
		if !validInstant(pending) || used || len(r.RecoveryHashes) != 0 {
			return safeerror.NewFault(fault.Invalid, "invalid pending MFA factor")
		}
		return validateEnrollmentLifetime(pending.UTC().Sub(r.CreatedAt.UTC()))
	}
	if !validInstant(confirmed) || confirmed.UTC().Before(r.CreatedAt.UTC()) || !used || step < 0 || step > 253402300799/totpPeriodSeconds {
		return safeerror.NewFault(fault.Invalid, "invalid confirmed MFA factor")
	}
	return validateRecoveryHashes(r.RecoveryHashes)
}
func validInstant(now temporal.DateTime) bool {
	return now.UTC().Unix() >= 0 && now.UTC().Nanosecond()%1000 == 0
}
func (r Record) same(other Record) bool {
	return r.ID == other.ID && r.Address == other.Address && r.Subject == other.Subject && r.Ciphertext == other.Ciphertext && r.CreatedAt == other.CreatedAt && r.PendingUntil == other.PendingUntil && r.ConfirmedAt == other.ConfirmedAt && r.LastStep == other.LastStep && slices.Equal(r.RecoveryHashes, other.RecoveryHashes)
}
func (r Record) encryptionContext() (encryption.Context, error) {
	owner, err := r.Address.SubjectKey(r.Subject)
	if err != nil {
		return encryption.Context{}, err
	}
	return factorContext(owner, r.ID)
}

// factorContext binds a factor envelope to its opaque subject key and factor
// generation, so key rotation can re-encrypt without loading the subject.
func factorContext(owner string, generation model.ID[Record]) (encryption.Context, error) {
	return encryption.NewContext("auth.mfa.totp.v1", secret.New(owner+":"+generation.String()))
}
