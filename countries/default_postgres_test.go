package countries

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestPostgresOnlyOneDefaultCountry(t *testing.T) {
	fixture := extensiontest.Open(t, Migrations())
	if _, err := Seed(t.Context(), fixture.Store); err != nil {
		t.Fatal(err)
	}
	if found, err := Default(t.Context(), fixture.Store); err != nil || found.IsSet() {
		t.Fatal("seeding chose a default", err)
	}
	for _, code := range []Code{"MY", "SG", "SG"} {
		if err := SetDefault(t.Context(), fixture.Store, code); err != nil {
			t.Fatal(err)
		}
		found, err := Default(t.Context(), fixture.Store)
		country, ok := found.Get()
		if err != nil || !ok || country.ISO2 != code {
			t.Fatal("default country", code, err)
		}
	}
	if err := SetDefault(t.Context(), fixture.Store, "ZZ"); !errors.Is(err, database.NotFound) {
		t.Fatal("missing default country", err)
	}
	if found, err := Default(t.Context(), fixture.Store); err != nil || defaultCode(found) != "SG" {
		t.Fatal("failed SetDefault changed the default", err)
	}
	if err := fixture.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		_, err := orm.Update(ctx, tx, Countries.Table.Query(), Countries.Table.Key(), Code("MY"), orm.Set(Countries.IsDefault, true))
		return err
	}); err == nil {
		t.Fatal("a second default country was stored")
	}
}

func TestPostgresConcurrentSetDefaultCallsRunInTurn(t *testing.T) {
	fixture := extensiontest.Open(t, Migrations())
	if _, err := Seed(t.Context(), fixture.Store); err != nil {
		t.Fatal(err)
	}
	if err := SetDefault(t.Context(), fixture.Store, "MY"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan error, 2)
	// A held lock on the current default stops the first call in progress, so
	// the second call starts before the first one commits.
	if err := fixture.Store.Write(bounded, func(ctx context.Context, tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT iso2 FROM foundry_countries WHERE iso2 = 'MY' FOR UPDATE`); err != nil {
			return err
		}
		waitUntil := func(condition string) error {
			poll := time.NewTicker(5 * time.Millisecond)
			defer poll.Stop()
			for {
				var met bool
				if err := database.ScanOne(ctx, tx, condition, nil, &met); err != nil {
					return err
				}
				if met {
					return nil
				}
				select {
				case <-poll.C:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		go func() { results <- SetDefault(bounded, fixture.Store, "SG") }()
		// The first call waits for this transaction.
		if err := waitUntil(`SELECT EXISTS (
SELECT FROM pg_catalog.pg_locks AS first WHERE NOT first.granted
AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(first.pid)))`); err != nil {
			return err
		}
		go func() { results <- SetDefault(bounded, fixture.Store, "TH") }()
		// The second call waits for the first one.
		return waitUntil(`SELECT EXISTS (
SELECT FROM pg_catalog.pg_locks AS first, pg_catalog.pg_locks AS second
WHERE NOT first.granted AND NOT second.granted
AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(first.pid))
AND first.pid = ANY(pg_catalog.pg_blocking_pids(second.pid)))`)
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal("concurrent SetDefault", err)
		}
	}
	if found, err := Default(t.Context(), fixture.Store); err != nil || defaultCode(found) != "TH" {
		t.Fatal("the later call did not move the default", defaultCode(found), err)
	}
}

func TestPostgresSingleDefaultMigrationRefusesExistingDuplicates(t *testing.T) {
	definitions := Migrations()
	fixture := extensiontest.Open(t, definitions[:1])
	if _, err := Seed(t.Context(), fixture.Store); err != nil {
		t.Fatal(err)
	}
	apply := func(statement string) error {
		return fixture.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, statement)
			return err
		})
	}
	if err := apply(`UPDATE foundry_countries SET is_default = iso2 IN ('MY','SG')`); err != nil {
		t.Fatal(err)
	}
	migration := definitions[1]
	if migration.Key.ID != SingleDefaultCountry || len(migration.SQL) != 2 {
		t.Fatal("unexpected migration history")
	}
	if err := apply(migration.SQL[0]); err == nil {
		t.Fatal("migration silently accepted two defaults")
	}
	if err := apply(`UPDATE foundry_countries SET is_default = false WHERE iso2 = 'SG'`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range migration.SQL {
		if err := apply(statement); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := Default(t.Context(), fixture.Store); err != nil || defaultCode(found) != "MY" {
		t.Fatal("existing single default changed", err)
	}
}
func defaultCode(found value.Optional[Country]) Code {
	country, _ := found.Get()
	return country.ISO2
}
