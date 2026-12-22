package passwords_test

import (
	"context"
	"errors"
	"testing"

	"foundry.test/consumer/passwords"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/ormauth"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/database"
	orm "github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/secret"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func TestPostgresORMPasswordModel(t *testing.T) {
	ctx := t.Context()
	db := pgtest.Isolate(t).Open(t)
	if _, err := db.Exec(ctx, `CREATE TABLE password_accounts(id uuid PRIMARY KEY,email text NOT NULL UNIQUE,digest text NOT NULL,backup text,enabled boolean NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	config := password.DefaultConfig()
	config.Parameters = password.Parameters{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}
	oldHasher, err := password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	config.Parameters.Iterations++
	hasher, err := password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := password.NewPlaintext(secret.New("exact input"))
	if err != nil {
		t.Fatal(err)
	}
	request := passwords.LoginRequest{Email: "member@example.test", Password: plain}
	account, err := passwords.CreateAccount(ctx, db, oldHasher, request)
	if err != nil {
		t.Fatal(err)
	}
	login, err := passwords.NewORMLogin(db, hasher, func(context.Context, passwords.Account) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	result, err := passwords.Authenticate(ctx, login, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Subject().ID != account.ID || result.Subject().Digest == account.Digest || result.Proof().Assurance() != auth.Authenticated {
		t.Fatal("login lost the model or the rehash result")
	}

	binding := ormauth.PasswordModel(db, passwords.AccountRecords.Table, passwords.AccountRecords.Email, passwords.AccountRecords.Digest)
	current := result.Subject()
	if binding.Hash(current) != current.Digest {
		t.Fatal("hash accessor did not read the stored field")
	}
	lost, err := binding.Rehash(ctx, current, account.Digest, account.Digest)
	if err != nil || lost.IsSet() {
		t.Fatal("rehash replaced a hash that is no longer stored", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if stopped, err := binding.Rehash(cancelled, current, current.Digest, account.Digest); !errors.Is(err, context.Canceled) || stopped.IsSet() {
		t.Fatal("a failed update read as a lost rehash", err)
	}
	won, err := binding.Rehash(ctx, current, current.Digest, account.Digest)
	if updated, present := won.Get(); err != nil || !present || updated.Digest != account.Digest {
		t.Fatal("rehash did not replace the stored hash", err)
	}
	if err := db.Transaction(ctx, func(tx *database.Tx) error {
		locked, err := binding.Lock(ctx, tx, current)
		if err != nil {
			return err
		}
		if row, present := locked.Get(); !present || row.Digest != account.Digest {
			return errors.New("lock did not read the current row")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	missing, err := binding.Lookup(ctx, "other@example.test")
	if err != nil || missing.IsSet() {
		t.Fatal("unknown login resolved", err)
	}
	if _, err := orm.Update(ctx, db, passwords.AccountRecords.Query(), passwords.AccountRecords.Key(), account.ID, orm.Set(passwords.AccountRecords.Enabled, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := passwords.Authenticate(ctx, login, request); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("disabled account authenticated", err)
	}
}
