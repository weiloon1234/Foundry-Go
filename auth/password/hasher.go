package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// Hasher owns bounded CPU/memory admission. Share one instance across the
// application's login/reset paths. It owns no database, models or goroutines
// between operations; constructing it performs no hashing or other I/O.
type Hasher struct {
	config   Config
	gate     *credential.Gate
	argon2id func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte
}

// New validates config and creates a hasher with bounded operation admission.
func New(config Config) (*Hasher, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Hasher{config: config, gate: credential.NewGate(config.MaxConcurrent, config.Timeout), argon2id: argon2.IDKey}, nil
}

// Validate checks that the hasher is configured and its policy is valid.
func (h *Hasher) Validate() error {
	if h == nil || h.gate == nil {
		return safeerror.NewFault(fault.Invalid, "password hasher is not configured")
	}
	return h.config.Validate()
}

// Hash uses a fresh random salt and the configured issuance policy. Timeout bounds
// admission. Once the KDF starts, it completes and Hash returns the result even
// if the deadline passed. An error returns a zero Hash.
func (h *Hasher) Hash(ctx context.Context, plain Plaintext) (Hash, error) {
	if err := h.Validate(); err != nil {
		return Hash{}, err
	}
	if err := plain.Validate(); err != nil {
		return Hash{}, err
	}
	var result Hash
	err := h.gate.Execute(ctx, func(op context.Context) error {
		salt := make([]byte, SaltBytes)
		if _, err := rand.Read(salt); err != nil {
			return safeerror.WrapFailure(fault.Internal, "password salt generation failed", err)
		}
		if err := op.Err(); err != nil {
			return err
		}
		p := h.config.Parameters
		input := []byte(plain.value.Reveal())
		defer clear(input)
		key := h.argon2id(input, salt, p.Iterations, p.MemoryKiB, p.Parallelism, KeyBytes)
		defer clear(key)
		result = encodedHash(p, salt, key)
		return nil
	})
	if err != nil {
		return Hash{}, err
	}
	return result, nil
}

// Check compares derived keys in constant time. A mismatch is false with no
// error; malformed/unsupported hashes and resource-ceiling violations are errors.
// Login adapters must expose one unauthenticated response without disclosing
// which condition occurred. Bounds are checked before allocating Argon2 memory.
// Once verification starts, Check returns the completed result even if the
// admission deadline passed while it ran.
func (h *Hasher) Check(ctx context.Context, plain Plaintext, hash Hash) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	if err := plain.Validate(); err != nil {
		return false, err
	}
	encoded := hash.encoded.Reveal()
	parsed, err := parse(encoded)
	if err != nil {
		return false, err
	}
	if parsed.algorithm == bcryptHash {
		if parsed.bcryptCost > h.config.MaxBcryptCost {
			return false, safeerror.NewFault(fault.Invalid, "stored password hash exceeds verification policy")
		}
	} else if !parsed.parameters.within(h.config.VerifyLimit) {
		return false, safeerror.NewFault(fault.Invalid, "stored password hash exceeds verification policy")
	}
	matched := false
	err = h.gate.Execute(ctx, func(op context.Context) error {
		if err := op.Err(); err != nil {
			return err
		}
		input := []byte(plain.value.Reveal())
		defer clear(input)
		if parsed.algorithm == bcryptHash {
			// bcrypt only uses the first 72 bytes; matching the originating
			// verifier (for example PHP password_verify) keeps imports usable.
			err := bcrypt.CompareHashAndPassword([]byte(encoded), input[:min(len(input), 72)])
			matched = err == nil
			if err != nil && !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
				return safeerror.NewFault(fault.Invalid, "invalid or unsupported password hash")
			}
			return nil
		}
		p := parsed.parameters
		derive := h.argon2id
		if parsed.algorithm == argon2i {
			derive = argon2.Key
		}
		key := derive(input, parsed.salt, p.Iterations, p.MemoryKiB, p.Parallelism, uint32(len(parsed.key)))
		defer clear(key)
		matched = subtle.ConstantTimeCompare(key, parsed.key) == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return matched, nil
}

// NeedsRehash reports divergence from this explicit issuance policy; it does
// not authenticate the input or write a replacement. Call only after successful
// Check and update using a compare-and-swap on the original stored hash. Changing
// policy may increase or decrease costs; choose it deliberately for deployment.
func (h *Hasher) NeedsRehash(hash Hash) (bool, error) {
	if err := h.Validate(); err != nil {
		return false, err
	}
	parsed, err := parse(hash.encoded.Reveal())
	if err != nil {
		return false, err
	}
	return parsed.algorithm != argon2id || parsed.parameters != h.config.Parameters || len(parsed.salt) != SaltBytes || len(parsed.key) != KeyBytes, nil
}
