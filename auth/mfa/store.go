package mfa

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// MaxEnrollmentLifetime is the longest Config.EnrollmentLifetime accepted.
const MaxEnrollmentLifetime = time.Hour

// MaxPrune is the largest limit one Prune call accepts; a limit below one or above it is refused.
const MaxPrune = 128

// Config declares the MFA namespace, issuer, enrollment and verification policy, and
// operation bounds.
type Config struct {
	// Namespace separates this application's and environment's factors in shared storage. It is required;
	// configured application assembly fills a zero value from the service namespace, adding ".auth.mfa" to
	// Application.
	Namespace keyspace.Namespace
	// Issuer is the service name shown in authenticator apps, under the same rules as Model.AccountLabel.
	// It is required; configured application assembly uses the application name when empty.
	Issuer string
	// EnrollmentLifetime is how long Confirm accepts an enrollment: 1ms to MaxEnrollmentLifetime in whole
	// microseconds (DefaultConfig: 10 minutes). Zero is refused.
	EnrollmentLifetime time.Duration
	// Window is how many 30-second TOTP steps before and after the server's step are accepted: 0 or 1
	// (DefaultConfig: 1). Zero accepts only the server's step.
	Window int
	// RecoveryCodes is how many recovery codes Confirm and RegenerateRecovery issue, from 1 to
	// MaxRecoveryCodes (DefaultConfig: 10).
	RecoveryCodes int
	// MaxConcurrent is how many factor operations run at once across the store's bindings, from 1 to 65536
	// (DefaultConfig: 128). Excess calls queue for at most min(Timeout, 5s), then fail with
	// fault.Overloaded.
	MaxConcurrent int
	// Timeout bounds one admitted operation, including its model callbacks and lockout calls
	// (DefaultConfig: 15s). Zero or negative is refused.
	Timeout time.Duration
}

// DefaultConfig returns default enrollment, TOTP-window, recovery-code and operation
// bounds for namespace and issuer.
func DefaultConfig(namespace keyspace.Namespace, issuer string) Config {
	return Config{Namespace: namespace, Issuer: issuer, EnrollmentLifetime: 10 * time.Minute, Window: 1, RecoveryCodes: DefaultRecoveryCodes, MaxConcurrent: 128, Timeout: 15 * time.Second}
}

// Validate checks namespace, issuer, enrollment lifetime, TOTP window, recovery-code
// count and operation bounds.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if !validLabel(c.Issuer) || c.Window < 0 || c.Window > 1 || c.RecoveryCodes < 1 || c.RecoveryCodes > MaxRecoveryCodes || c.MaxConcurrent < 1 || c.MaxConcurrent > 65536 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid MFA policy or operation bounds")
	}
	return validateEnrollmentLifetime(c.EnrollmentLifetime)
}
func validateEnrollmentLifetime(lifetime time.Duration) error {
	if lifetime < time.Millisecond || lifetime > MaxEnrollmentLifetime || lifetime%time.Microsecond != 0 {
		return safeerror.NewFault(fault.Invalid, "invalid MFA enrollment lifetime")
	}
	return nil
}

// Store borrows a transactional backend and immutable encryption keyring. One
// store bounds work across all model bindings. Construction performs no I/O.
type Store struct {
	backend Backend
	keys    *encryption.Keyring
	config  Config
	gate    *credential.Gate
}

// NewStore validates and borrows the backend and keyring and creates bounded
// factor-operation admission.
func NewStore(backend Backend, keys *encryption.Keyring, config Config) (*Store, error) {
	if nilvalue.Is(backend) {
		return nil, safeerror.NewFault(fault.Invalid, "MFA store requires a backend")
	}
	if err := keys.Validate(); err != nil {
		return nil, err
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Store{backend: backend, keys: keys, config: config, gate: credential.NewGate(config.MaxConcurrent, config.Timeout)}, nil
}

// Validate checks that the store is configured.
func (s *Store) Validate() error {
	if s == nil || s.gate == nil {
		return safeerror.NewFault(fault.Invalid, "MFA store is not configured")
	}
	return nil
}
