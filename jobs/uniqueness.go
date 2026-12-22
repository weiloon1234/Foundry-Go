package jobs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// UniqueKey is a payload-owned business identity, separate from a dispatch ID.
// Its hash is captured in the envelope; raw key text is never persisted.
type UniqueKey[P any] struct{ text string }

// NewUniqueKey constructs a payload-owned business key containing 1 to 4096 bytes.
func NewUniqueKey[P any](text string) (UniqueKey[P], error) {
	if len(text) == 0 || len(text) > 4096 {
		return UniqueKey[P]{}, safeerror.NewFault(fault.Invalid, "job uniqueness key must contain 1 to 4096 bytes")
	}
	return UniqueKey[P]{text: text}, nil
}

// Format writes a fixed description without exposing raw business key text.
func (UniqueKey[P]) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("job uniqueness key")) }

// Unique suppresses other dispatch identities for the same name, version, queue
// and key for a fixed window from successful enqueue. Completion does not release
// that window. It is admission deduplication, not exactly-once execution.
// UntilProcessing releases the window as soon as the job's first attempt
// starts, so a new job with the same key can be queued while this one runs; the
// window still bounds how long a job that never starts suppresses others.
//
// A job recorded through an Outbox is checked when it is published, not at
// Enqueue, and the window starts when the queue accepts it. The outbox never
// drops a committed row: a refused row stays pending, is retried, and runs once
// the window has ended, or ends failed if its publication attempts run out
// first. To skip a duplicate, decide it inside the business transaction before
// Enqueue, or make the handler do nothing the second time.
type Unique[P any] struct {
	// Key is the business key that identifies duplicate dispatches; it is required whenever uniqueness is used.
	Key UniqueKey[P]
	// For is how long a successful enqueue suppresses other dispatches with the same key, in whole milliseconds from 1 ms to MaxDelay.
	For time.Duration
	// UntilProcessing releases the window when the job's first attempt starts, even if For has not
	// passed.
	UntilProcessing bool
}

// Uniqueness is the immutable heterogeneous adapter contract.
type Uniqueness struct {
	Digest          string        `json:"digest"`
	For             time.Duration `json:"for"`
	UntilProcessing bool          `json:"until_processing,omitzero"`
}

// Validate checks the digest and whole-millisecond suppression window. The zero policy disables uniqueness.
func (u Uniqueness) Validate() error {
	if u.Digest == "" && u.For == 0 {
		if u.UntilProcessing {
			return safeerror.NewFault(fault.Invalid, "until-processing uniqueness requires a key")
		}
		return nil
	}
	data, err := hex.DecodeString(u.Digest)
	if err != nil || len(data) != sha256.Size || hex.EncodeToString(data) != u.Digest || u.For < time.Millisecond || u.For > MaxDelay || u.For%time.Millisecond != 0 {
		return safeerror.NewFault(fault.Invalid, "invalid job uniqueness window")
	}
	return nil
}
func (u Unique[P]) capture(name Name, version Version) (Uniqueness, error) {
	if u.Key.text == "" && u.For == 0 && !u.UntilProcessing {
		return Uniqueness{}, nil
	}
	if u.Key.text == "" {
		return Uniqueness{}, safeerror.NewFault(fault.Invalid, "job uniqueness requires a key")
	}
	digest := sha256.Sum256([]byte(string(name) + "\x00" + strconv.FormatUint(uint64(version), 10) + "\x00" + u.Key.text))
	result := Uniqueness{Digest: hex.EncodeToString(digest[:]), For: u.For, UntilProcessing: u.UntilProcessing}
	return result, result.Validate()
}

// ErrNotUnique is the fault.Conflict error an enqueue returns while an earlier job with the same name, version, queue and unique key still holds its uniqueness window.
var ErrNotUnique = safeerror.Sentinel(fault.Conflict, "job uniqueness window is active")
