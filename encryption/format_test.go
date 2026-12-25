package encryption

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/secret"
)

// Applications store envelopes. A change of the envelope, of the key encoding or
// of the authenticated context makes this value unreadable, and theirs with it.
func TestStoredEnvelopeStaysReadable(t *testing.T) {
	key, err := ParseKey("primary", secret.New("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := ParseCiphertext("fg1:primary:oKGio6SlpqeoqaqrlWwTXyCvIskDCfK2cnhXz7a6oeNeCbd5-EG1Qg")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := testRing(t, key.ID(), key).Decrypt(t.Context(), testContext(t, "auth.mfa.totp.v1", "tenant:one/member:7"), stored)
	if err != nil || plain.Reveal() != "stored value" {
		t.Fatal("an envelope of an earlier release is not readable", err)
	}
}

func TestContextKeepsTheBoundaryBetweenPurposeAndBinding(t *testing.T) {
	key := testKey(t, "primary")
	ring := testRing(t, key.ID(), key)
	sealed, err := ring.Encrypt(t.Context(), testContext(t, "records.v1", "2:owner"), secret.New("value"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := ring.Decrypt(t.Context(), testContext(t, "records.v12", ":owner"), sealed); err == nil || !plain.IsZero() {
		t.Fatal("a byte moved from the binding to the purpose was accepted")
	}
}
