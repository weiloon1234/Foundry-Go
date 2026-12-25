package credential

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
)

func TestRandomTokenSharedGenerationPreservesCredentialWireFormat(t *testing.T) {
	for range 20 {
		token, digest, err := New()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(token.Reveal())
		if err != nil || len(raw) != SecretBytes || len(token.Reveal()) != EncodedSecretBytes {
			t.Fatal("credential format changed", err)
		}
		expected := sha256.Sum256(raw)
		if digest.Hex() != hex.EncodeToString(expected[:]) {
			t.Fatal("credential digest changed")
		}
		again, err := Hash(token)
		if err != nil || !again.Equal(digest) {
			t.Fatal(err)
		}
	}
	raw := make([]byte, SecretBytes)
	for i := range raw {
		raw[i] = byte(i)
	}
	digest, err := Hash(secret.New(base64.RawURLEncoding.EncodeToString(raw)))
	if err != nil {
		t.Fatal(err)
	}
	expected := sha256.Sum256(raw)
	if digest.Hex() != hex.EncodeToString(expected[:]) {
		t.Fatal("existing persisted token compatibility changed")
	}
}

// Session, token, challenge and factor rows are found by these keys. A key that
// is built differently finds none of the stored rows.
func TestStoredKeysKeepTheirFormat(t *testing.T) {
	scope, err := AddressKey(keyspace.Namespace{Application: "shop", Environment: "production"}, "web", "members", "members")
	if err != nil || scope != "87c5612d099e3a03da9a1d1e2947636962d7a924c0e166f6e381850631e5759b" {
		t.Error("the key of an address changed", scope, err)
	}
	identity, err := model.NewReference[struct{}]("members", int64(7), codec.Signed[int64]()).Identity()
	if err != nil {
		t.Fatal(err)
	}
	subject, err := SubjectKey(scope, "members", identity)
	if err != nil || subject != "4ac7586c95261a4bd857a959cfb4b20d2d89c4df5724bf6d1c7f30f2dbc4d909" {
		t.Error("the key of a subject changed", subject, err)
	}
	if binding := Fingerprint("one", "two").Hex(); binding != "33688af4ac8c7316a90560422a92d5cd66fff0de701f56a962e61b10734ed79c" {
		t.Error("the fingerprint of a binding changed", binding)
	}
}
