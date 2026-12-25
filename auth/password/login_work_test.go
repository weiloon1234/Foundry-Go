package password_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

type account struct {
	ID     int64
	Digest password.Hash
}

func (a account) reference() model.Reference[account, int64] {
	return model.NewReference[account]("accounts", a.ID, codec.Signed[int64]())
}
func (a account) FoundryIdentity() (model.Identity, error) { return a.reference().Identity() }

// A rejected login that costs less than a wrong password shows from outside
// which accounts exist. Each rejection below derives one key at the configured cost.
func TestEveryRejectedLoginDerivesOneKey(t *testing.T) {
	config := password.DefaultConfig()
	config.Parameters = password.TestParameters()
	hasher, err := password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	plaintext := func(text string) password.Plaintext {
		plain, err := password.NewPlaintext(secret.New(text))
		if err != nil {
			t.Fatal(err)
		}
		return plain
	}
	stored, err := hasher.Hash(t.Context(), plaintext("right password"))
	if err != nil {
		t.Fatal(err)
	}
	overBudget, err := password.ParseHash(secret.New(strings.Replace(stored.Encoded().Reveal(), "m=8,", "m=262144,", 1)))
	if err != nil {
		t.Fatal(err)
	}
	var derived []password.Parameters
	password.RecordDerivations(hasher, func(p password.Parameters) { derived = append(derived, p) })
	accounts := map[string]account{"known": {1, stored}, "no usable password": {ID: 2}, "hash over the verification limit": {3, overBudget}}
	unexpected := errors.New("a rejected login went on")
	login, err := auth.NewPasswordLogin(
		auth.DefineProvider("accounts", account{}.reference(), func(context.Context, int64) (value.Optional[account], error) {
			return value.Optional[account]{}, unexpected
		}, func(context.Context, account) (bool, error) { return false, unexpected }),
		hasher,
		auth.PasswordModel[account, string]{
			Lookup: func(_ context.Context, name string) (value.Optional[account], error) {
				if found, ok := accounts[name]; ok {
					return value.Set(found), nil
				}
				return value.Optional[account]{}, nil
			},
			Lock: func(context.Context, *database.Tx, account) (value.Optional[account], error) {
				return value.Optional[account]{}, unexpected
			},
			Hash: func(a account) password.Hash { return a.Digest },
			Rehash: func(context.Context, account, password.Hash, password.Hash) (value.Optional[account], error) {
				return value.Optional[account]{}, unexpected
			},
			RequiresMFA: func(context.Context, account) (bool, error) { return false, unexpected },
		}, auth.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"known", "unknown", "no usable password", "hash over the verification limit"} {
		derived = nil
		if _, err := login.Authenticate(t.Context(), name, plaintext("wrong password")); !errors.Is(err, auth.Unauthenticated) {
			t.Error("wrong rejection", name, err)
		}
		if !slices.Equal(derived, []password.Parameters{config.Parameters}) {
			t.Error("the work of a rejected login differs", name, derived)
		}
	}
}
