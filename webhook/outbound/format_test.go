package outbound

import (
	"bytes"
	"testing"

	"github.com/weiloon1234/Foundry-Go/encryption"
	store "github.com/weiloon1234/Foundry-Go/internal/webhookstore"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// An application shows a signing secret once and then keeps only this envelope. A
// change of the format stops every delivery until each receiver has a new secret.
func TestStoredSigningSecretStaysReadable(t *testing.T) {
	key, err := encryption.ParseKey("primary", secret.New("AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"))
	if err != nil {
		t.Fatal(err)
	}
	ring, err := encryption.NewKeyring(key.ID(), key)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := model.ParseID[store.Endpoint]("0193fd8c-2075-7000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	id, err := model.ParseID[store.Secret]("0193fd8c-2075-7000-8000-000000000002")
	if err != nil {
		t.Fatal(err)
	}
	stored := store.Secret{ID: id, EndpointID: endpoint, Ciphertext: "fg1:primary:oKGio6SlpqeoqaqrkXAPSCaUQ_4nJsakVjyCuRPlGkH9-wYtrEFi_j75MGmfIwGt9noUfzT9Q7B-HsuRfyYZuOVgXNqwUObqX2ESYNAV"}
	keys, err := (&Service{keys: ring}).decryptSecrets(t.Context(), []store.Secret{stored})
	if err != nil || len(keys) != 1 || !bytes.HasPrefix(keys[0], []byte{0, 1, 2, 3}) || len(keys[0]) != 32 {
		t.Fatal("a signing secret of an earlier release is not readable", err)
	}
}
