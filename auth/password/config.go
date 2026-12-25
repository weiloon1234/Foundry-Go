// Package password provides bounded Argon2id hashing and verification. Hashes
// and plaintext remain distinct redacted values. Login eligibility, throttling,
// MFA and credential issuance belong to the model-first authentication flow.
package password

import (
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	// MaxPasswordBytes is the longest plaintext password NewPlaintext accepts.
	MaxPasswordBytes = 4096
	// MaxEncodedBytes is the longest encoded hash ParseHash and Check accept.
	MaxEncodedBytes = 512
	// MaxMemoryKiB is the highest Argon2 memory cost in KiB (1 GiB) accepted in Parameters and in stored
	// hashes.
	MaxMemoryKiB uint32 = 1024 * 1024
	// MaxIterations is the highest Argon2 pass count accepted in Parameters and in stored hashes.
	MaxIterations uint32 = 16
	// MaxParallelism is the highest Argon2 lane count accepted in Parameters and in stored hashes.
	MaxParallelism uint8 = 16
	// SaltBytes is the salt length of hashes Hash creates; NeedsRehash reports any other length.
	SaltBytes = 16
	// KeyBytes is the derived key length of hashes Hash creates; NeedsRehash reports any other length.
	KeyBytes = 32
)

// Parameters measures memory in KiB and iterations in passes. These values
// affect resource use, not password validation rules. No implicit normalization
// or truncation is performed. ParseHash accepts bounded older costs; new hashing
// requires at least 19 MiB and two passes, with 64 MiB/three passes the default.
// TestParameters is the one exception, in a test binary only.
type Parameters struct {
	// MemoryKiB is the Argon2 memory cost in KiB, from 8 times Parallelism up to MaxMemoryKiB; Config.Validate requires at least 19 MiB for new hashes.
	MemoryKiB uint32
	// Iterations is the number of Argon2 passes, from 1 to MaxIterations; Config.Validate requires at least 2 for new hashes.
	Iterations uint32
	// Parallelism is the Argon2 lane count, from 1 to MaxParallelism.
	Parallelism uint8
}

// Validate checks supported memory, iteration and parallelism bounds.
func (p Parameters) Validate() error {
	if p.Parallelism < 1 || p.Parallelism > MaxParallelism || p.Iterations < 1 || p.Iterations > MaxIterations || p.MemoryKiB < 8*uint32(p.Parallelism) || p.MemoryKiB > MaxMemoryKiB {
		return safeerror.NewFault(fault.Invalid, "password hash parameters exceed supported bounds")
	}
	return nil
}
func (p Parameters) within(limit Parameters) bool {
	return p.MemoryKiB <= limit.MemoryKiB && p.Iterations <= limit.Iterations && p.Parallelism <= limit.Parallelism
}

// Config sets issuance costs and separate verification ceilings for existing
// hashes. At most MaxConcurrent KDFs run, each bounded by VerifyLimit.MemoryKiB.
// Each running Argon2 check allocates its hash's memory cost: 64 MiB with the
// default Parameters, up to VerifyLimit.MemoryKiB (128 MiB by default) for
// stored hashes with other costs. The default of 4 therefore keeps up to 256 MiB in
// use (512 MiB worst case). Without a memory limit such as GOMEMLIMIT, the Go heap
// grows to a little more than twice that during a burst and gives it back later.
// Size MaxConcurrent to the instance's memory budget.
// Excess requests queue for at most min(Timeout, 5s), then fail with
// fault.Overloaded (HTTP 503) before any KDF work starts.
// Timeout bounds admission. A started KDF owns its slot until it completes and
// its result is returned even if the deadline passed while it ran.
type Config struct {
	// Parameters are the Argon2id costs Hash uses and NeedsRehash compares against: at least 19 MiB and two
	// passes, or TestParameters in a test binary, within VerifyLimit (DefaultConfig: 64 MiB, 3 passes, 4 lanes).
	Parameters Parameters
	// VerifyLimit is the highest cost of a stored Argon2 hash that Check runs; a costlier hash is an error,
	// not a mismatch (DefaultConfig: 128 MiB, 6 passes, 8 lanes).
	VerifyLimit Parameters
	// MaxBcryptCost bounds verification of imported bcrypt hashes; each step
	// doubles the work (12 is roughly 250ms). Zero rejects bcrypt hashes.
	MaxBcryptCost int
	// MaxConcurrent is how many key derivations run at once, from 1 to 64 (DefaultConfig: 4).
	MaxConcurrent int
	// Timeout bounds admission to a derivation slot (DefaultConfig: 5s); a started derivation is not cut
	// off. Zero or negative is refused.
	Timeout time.Duration
}

// DefaultConfig returns default Argon2id parameters, verification ceilings, bcrypt
// ceiling and admission bounds.
func DefaultConfig() Config {
	return Config{Parameters: Parameters{MemoryKiB: 64 * 1024, Iterations: 3, Parallelism: 4},
		VerifyLimit:   Parameters{MemoryKiB: 128 * 1024, Iterations: 6, Parallelism: 8},
		MaxBcryptCost: 13, MaxConcurrent: 4, Timeout: 5 * time.Second}
}

// TestParameters returns the lowest Argon2id cost: 8 KiB, one pass, one lane.
// A hash of this cost does not protect a password. Config.Validate accepts the
// value only in a binary that go test built; every other program refuses it, even
// when its configuration supplies it.
func TestParameters() Parameters {
	return Parameters{MemoryKiB: 8, Iterations: 1, Parallelism: 1}
}

// Validate checks hash strength, verification ceilings, bcrypt cost and operation
// bounds. TestParameters passes the strength check in a test binary only.
func (c Config) Validate() error {
	if err := c.Parameters.Validate(); err != nil {
		return err
	}
	if err := c.VerifyLimit.Validate(); err != nil {
		return err
	}
	strong := c.Parameters.MemoryKiB >= 19*1024 && c.Parameters.Iterations >= 2
	if c.Parameters == TestParameters() {
		if !testing.Testing() {
			return safeerror.NewFault(fault.Invalid, "password test parameters are refused outside a test binary")
		}
		strong = true
	}
	if !strong || !c.Parameters.within(c.VerifyLimit) || c.MaxConcurrent < 1 || c.MaxConcurrent > 64 || c.Timeout <= 0 || c.MaxBcryptCost != 0 && (c.MaxBcryptCost < 4 || c.MaxBcryptCost > 31) {
		return safeerror.NewFault(fault.Invalid, "invalid password hashing policy or capacity")
	}
	return nil
}
