package configured_test

import (
	"context"
	"testing"
	"time"

	"foundry.test/consumer/configured"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/settings"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func TestPostgresSwitchSignupReportsRealChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := pgtest.Open(t, func(c *postgres.Config) { c.Pool.MaxOpen, c.Pool.MaxIdle = 6, 6 })
	owners, err := extensions.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	config := extensions.DefaultConfig()
	config.Schema = pgtest.Namespace(t, db)
	store, err := extensions.New(db, owners, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		for _, definition := range settings.Migrations() {
			for _, sql := range definition.SQL {
				if _, err := tx.Exec(ctx, sql); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	manager, err := settings.New(store, configured.Signup.RegistrationWith(settings.Options[configured.SignupRules]{Cache: time.Minute}))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		var changed bool
		if err := db.Transaction(ctx, func(tx *database.Tx) (err error) {
			changed, err = configured.SwitchSignup(ctx, tx, manager, true)
			return err
		}); err != nil || changed != want {
			t.Fatal("call", i, "changed", changed, err)
		}
	}
	if rules, err := configured.Signup.GetOr(ctx, manager, configured.SignupRules{}); err != nil || rules != (configured.SignupRules{Open: true, InviteOnly: true}) {
		t.Fatal("the other part of the setting changed", rules, err)
	}

	// Two calls ask for the same new value. The second one starts while the first transaction
	// is open, waits for its end and finds nothing to change.
	var again bool
	second := make(chan error, 1)
	if err := db.Transaction(ctx, func(tx *database.Tx) error {
		changed, err := configured.SwitchSignup(ctx, tx, manager, false)
		if err != nil || !changed {
			t.Error("first of two calls", changed, err)
		}
		go func() {
			second <- db.Transaction(ctx, func(tx *database.Tx) (err error) {
				again, err = configured.SwitchSignup(ctx, tx, manager, false)
				return err
			})
		}()
		for blocked := false; !blocked; {
			if err := database.ScanOne(ctx, tx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_locks AS waiting
WHERE NOT waiting.granted AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(waiting.pid)))`, nil, &blocked); err != nil {
				return err // The deadline of ctx ends this loop when the second call never waits.
			}
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	if err := <-second; err != nil || again {
		t.Fatal("second of two calls", again, err)
	}
}
