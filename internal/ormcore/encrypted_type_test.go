package ormcore

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/encrypted"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/value"
)

type wrappedEncryption struct{ encrypted.Text }
type encryptionLookalike struct{}

func (encryptionLookalike) Seal()                          {}
func (encryptionLookalike) Open()                          {}
func (encryptionLookalike) Equal(encryptionLookalike) bool { return true }

type foreignOpenEncryption struct{ encrypted.Text }

func (foreignOpenEncryption) Open(context.Context, *encryption.Keyring, encryption.Context) (string, error) {
	panic("must not run during discovery")
}

type variadicEqualEncryption struct{ encrypted.Text }

func (variadicEqualEncryption) Equal(...encrypted.Text) bool {
	panic("must not run during discovery")
}

// EncryptedType names each method of the contract, so a new method needs a new lookup.
func TestEncryptedTypeCoversItsContract(t *testing.T) {
	contract := reflect.TypeFor[encrypted.Value[encrypted.Text]]()
	names := make([]string, contract.NumMethod())
	for i := range names {
		names[i] = contract.Method(i).Name
	}
	if !slices.Equal(names, []string{"Equal", "Open", "Seal"}) {
		t.Fatalf("encrypted.Value has the methods %v", names)
	}
}

func TestEncryptedType(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[encrypted.Value[encrypted.Text]](), reflect.TypeFor[wrappedEncryption](), reflect.TypeFor[encrypted.Text](), reflect.TypeFor[encrypted.JSON[struct{ Text string }]](),
		reflect.TypeFor[value.Nullable[encrypted.Text]](), reflect.TypeFor[value.Nullable[value.Nullable[encrypted.Text]]](),
	} {
		if !EncryptedType(typ) {
			t.Fatalf("missed encrypted type %v", typ)
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[string](), reflect.TypeFor[value.Nullable[string]](), reflect.TypeFor[encryptionLookalike](), reflect.TypeFor[foreignOpenEncryption](), reflect.TypeFor[variadicEqualEncryption]()} {
		if EncryptedType(typ) {
			t.Fatalf("misidentified %v", typ)
		}
	}
}
