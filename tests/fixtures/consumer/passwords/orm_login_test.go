package passwords_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"foundry.test/consumer/passwords"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/ormauth"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestORMAuthenticationRefusesAMissingDatabaseAndAnUnstatedFactorPolicy(t *testing.T) {
	provider := ormauth.Provider("password.accounts", nil, passwords.AccountRecords.Table, func(context.Context, passwords.Account) (bool, error) { return true, nil })
	err := provider.Validate()
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), `"password.accounts"`) || !strings.Contains(err.Error(), "requires a database") {
		t.Fatal(err)
	}
	binding := ormauth.PasswordModel(nil, passwords.AccountRecords.Table, passwords.AccountRecords.Email, passwords.AccountRecords.Digest)
	binding.RequiresMFA = func(context.Context, passwords.Account) (bool, error) { return false, nil }
	if err := binding.Validate(); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "requires a database") {
		t.Fatal(err)
	}
	complete := ormauth.PasswordModel(&database.DB{}, passwords.AccountRecords.Table, passwords.AccountRecords.Email, passwords.AccountRecords.Digest)
	if complete.Lookup == nil || complete.Lock == nil || complete.Hash == nil || complete.Rehash == nil || complete.RequiresMFA != nil {
		t.Fatal("unexpected default callbacks")
	}
	if complete.Validate() == nil {
		t.Fatal("binding without a factor policy accepted")
	}
	var account passwords.Account
	if complete.Hash(account) != (password.Hash{}) {
		t.Fatal("zero model has a hash")
	}
	var _ auth.PasswordModel[passwords.Account, string] = complete
}
