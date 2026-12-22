package lockout

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeformat"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// Generation is a random window identity. It prevents an expired/reset window
// from being confused with a newly created window that has the same counters.
// This adapter token is not an authentication credential.
type Generation struct{ token secret.String }

// NewGeneration creates a random generation digest for a new lockout window.
func NewGeneration() (Generation, error) {
	_, digest, err := credential.New()
	if err != nil {
		return Generation{}, err
	}
	return Generation{secret.New(digest.Hex())}, nil
}

// ParseGeneration restores a generation from its hexadecimal digest.
func ParseGeneration(text string) (Generation, error) {
	digest, err := credential.ParseDigest(text)
	if err != nil {
		return Generation{}, err
	}
	return Generation{secret.New(digest.Hex())}, nil
}

// Validate checks that the generation contains a valid digest.
func (g Generation) Validate() error { _, err := credential.ParseDigest(g.Token()); return err }

// Token exposes the generation's hexadecimal adapter representation.
func (g Generation) Token() string {
	if g.token.IsZero() {
		return (credential.Digest{}).Hex()
	}
	return g.token.Reveal()
}

// String returns a generation label without exposing the token.
func (Generation) String() string { return "[lockout generation]" }

// GoString returns the redacted generation label for Go-syntax formatting.
func (g Generation) GoString() string { return g.String() }

// Format writes the generation label without exposing the token.
func (g Generation) Format(s fmt.State, verb rune) { safeformat.Label(s, verb, g.String()) }

// Snapshot is an admission's immutable adapter observation. It is not a lease or
// permission to skip the final state check. Revision changes on completed failure
// and successful clearing, so a late success cannot erase newer failures.
type Snapshot struct {
	// Generation identifies the window the attempt was admitted to; completing against another window
	// reports StatusExpired.
	Generation Generation
	// Revision counts the window's completed changes at admission; a success clears the window only while
	// it is unchanged.
	Revision uint32
}

// Validate checks the snapshot's generation token.
func (s Snapshot) Validate() error { return s.Generation.Validate() }
