package auth

import (
	"fmt"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// CredentialName identifies a declared input source, such as api.bearer.
// It is not a guard name, permission, cookie name or credential value.
type CredentialName string

// MaxCredentials is the most sources one Credentials set holds, counting secrets and bound credentials,
// and the most sources an HTTP authentication adapter declares. More are refused with fault.Invalid.
const MaxCredentials = 32

// MaxCredentialBytes is the longest credential secret accepted, in bytes. NewCredentials refuses a longer
// one as Unauthenticated, not as an invalid declaration.
const MaxCredentialBytes = 16 << 10

// MaxCredentialsBytes is the most secret bytes NewCredentials accepts across all sources of one set;
// exceeding the total is refused as Unauthenticated.
const MaxCredentialsBytes = 64 << 10

// Credential is a transport adapter's input. Omit missing sources entirely;
// a present empty secret is invalid and must not become anonymous access.
type Credential struct {
	// Name is the input source the secret was read from, matched against a guard strategy's source. It must
	// match ^[a-z0-9][a-z0-9_.-]*$, hold at most 128 bytes and appear only once in a set.
	Name CredentialName
	// Secret is the raw value presented by the client. An empty one is refused as Unauthenticated.
	Secret secret.String
}

// Credentials is an immutable bounded input snapshot for one authorization
// scope. Routine formatting and JSON never expose its contents.
type Credentials struct {
	values map[CredentialName]secret.String
	bound  map[CredentialName]BoundCredential
}

// Format writes a credentials label without exposing secrets.
func (Credentials) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("authentication credentials")) }

// NewCredentials copies bounded credential secrets into a set, rejecting invalid or
// duplicate sources and empty or oversized secrets.
func NewCredentials(inputs ...Credential) (Credentials, error) {
	if len(inputs) > MaxCredentials {
		return Credentials{}, safeerror.NewFault(fault.Invalid, "too many authentication credential sources")
	}
	values := make(map[CredentialName]secret.String, len(inputs))
	size := 0
	for _, input := range inputs {
		if !identifier.Semantic(string(input.Name)) {
			return Credentials{}, safeerror.NewFault(fault.Invalid, "invalid authentication credential source")
		}
		if _, ok := values[input.Name]; ok {
			return Credentials{}, safeerror.NewFault(fault.Duplicate, "authentication credential source is repeated")
		}
		text := input.Secret.Reveal()
		if len(text) == 0 || len(text) > MaxCredentialBytes || len(text) > MaxCredentialsBytes-size {
			return Credentials{}, Unauthenticated.WithCause(nil)
		}
		size += len(text)
		values[input.Name] = secret.New(strings.Clone(text))
	}
	return Credentials{values: values}, nil
}

// Get returns an immutable secret for a declared source. Zero means absent;
// transport adapters cannot construct a present empty credential.
func (c Credentials) Get(name CredentialName) secret.String { return c.values[name] }
