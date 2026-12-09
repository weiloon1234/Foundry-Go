package settings

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/extensions"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func openObservedSettingsStore(t *testing.T, declarations ...lifecycle.Declaration) (*database.DB, *extensions.Store, string) {
	t.Helper()
	scope := pgtest.Isolate(t)
	config := scope.Config()
	adapter, err := postgres.New(config)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Prepare(adapter, config.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if len(declarations) > 0 {
		observers, err := lifecycle.NewObservers(declarations...)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.BindObservers(observers); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	owners, err := extensions.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	extConfig := extensions.DefaultConfig()
	extConfig.Schema = scope.Schema()
	extStore, err := extensions.New(db, owners, extConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := extStore.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := extStore.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		for _, definition := range Migrations() {
			for _, statement := range definition.SQL {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return db, extStore, scope.Schema()
}

// Key.Remove and Reconcile must agree with the outer commit outcome: report the
// committed change beside an after-commit failure, and report false/zero on
// rollback.
func TestSettingsRemoveAndReconcileMatchCommitOutcome(t *testing.T) {
	t.Run("remove committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("settings delete after-commit failure")
		decl, err := orm.NewObserver[store.Setting]("settings.test.delete_after_commit").Declare(func() orm.Hooks[store.Setting] {
			return orm.Hooks[store.Setting]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Setting]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		_, extStore, _ := openObservedSettingsStore(t, decl)
		key := Define("site.title", 1, contract.StringJSON[string](), Presentation{Label: "Title", Group: "site"})
		m, err := New(extStore, key.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := key.Upsert(t.Context(), m, "hello"); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		removed, err := key.Remove(t.Context(), m)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Remove error = %v, want the committed delete's after-commit failure", err)
		}
		if !removed {
			t.Errorf("Remove reported false after confirmed commit + late error, want true")
		}
		got, err := key.Get(t.Context(), m)
		if err != nil || got.IsSet() {
			t.Fatalf("Get after confirmed Remove = %v, %v, want absent", got, err)
		}
	})

	t.Run("remove rolled back at commit", func(t *testing.T) {
		_, extStore, _ := openObservedSettingsStore(t)
		key := Define("site.title", 1, contract.StringJSON[string](), Presentation{Label: "Title", Group: "site"})
		m, err := New(extStore, key.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := key.Upsert(t.Context(), m, "keep"); err != nil {
			t.Fatal(err)
		}
		if err := extStore.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_setting_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'setting delete rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_setting_delete AFTER DELETE ON foundry_settings DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_setting_delete()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := key.Remove(t.Context(), m)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Remove error = %v, want the rolled-back commit rejection", err)
		}
		if removed {
			t.Errorf("Remove reported true with a rolled-back transaction, want false")
		}
		if got, err := key.GetOr(t.Context(), m, ""); err != nil || got != "keep" {
			t.Fatalf("GetOr after rolled-back Remove = %q, %v, want keep", got, err)
		}
	})

	t.Run("reconcile committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("settings reconcile after-commit failure")
		decl, err := orm.NewObserver[store.Setting]("settings.test.reconcile_after_commit").Declare(func() orm.Hooks[store.Setting] {
			return orm.Hooks[store.Setting]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Setting]) error {
				if op == lifecycle.Update && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		_, extStore, _ := openObservedSettingsStore(t, decl)
		v1 := Define("mail.port", 1, contract.StringJSON[string](), Presentation{Label: "Old", Group: "mail"})
		m1, err := New(extStore, v1.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := v1.Ensure(t.Context(), m1, "587"); err != nil {
			t.Fatal(err)
		}
		v2 := Define("mail.port", 2, contract.IntegerJSON[int64](), Presentation{Kind: Number, Label: "New", Group: "mail"})
		m2, err := New(extStore, v2.RegistrationWith(Options[int64]{Upgrades: []Upgrade[int64]{
			UpgradeFrom(1, contract.StringJSON[string](), func(_ context.Context, old string) (int64, error) {
				return strconv.ParseInt(old, 10, 64)
			}),
		}}))
		if err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		reconciled, err := Reconcile(t.Context(), m2)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Reconcile error = %v, want the committed reconcile's after-commit failure", err)
		}
		if len(reconciled.Upgraded) != 1 || reconciled.Upgraded[0] != v2.Name() || len(reconciled.Presented) != 1 || reconciled.Presented[0] != v2.Name() {
			t.Errorf("Reconcile reported %+v after confirmed commit + late error, want Upgraded and Presented to contain %s", reconciled, v2.Name())
		}
		if got, err := v2.GetOr(t.Context(), m2, 0); err != nil || got != 587 {
			t.Fatalf("GetOr after confirmed Reconcile = %d, %v, want 587", got, err)
		}
	})

	t.Run("reconcile rolled back at commit", func(t *testing.T) {
		_, extStore, _ := openObservedSettingsStore(t)
		v1 := Define("mail.port", 1, contract.StringJSON[string](), Presentation{Label: "Old", Group: "mail"})
		m1, err := New(extStore, v1.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := v1.Ensure(t.Context(), m1, "587"); err != nil {
			t.Fatal(err)
		}
		v2 := Define("mail.port", 2, contract.IntegerJSON[int64](), Presentation{Kind: Number, Label: "New", Group: "mail"})
		m2, err := New(extStore, v2.RegistrationWith(Options[int64]{Upgrades: []Upgrade[int64]{
			UpgradeFrom(1, contract.StringJSON[string](), func(_ context.Context, old string) (int64, error) {
				return strconv.ParseInt(old, 10, 64)
			}),
		}}))
		if err != nil {
			t.Fatal(err)
		}
		if err := extStore.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_setting_reconcile() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'setting reconcile rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_setting_reconcile AFTER UPDATE ON foundry_settings DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_setting_reconcile()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		reconciled, err := Reconcile(t.Context(), m2)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Reconcile error = %v, want the rolled-back commit rejection", err)
		}
		if len(reconciled.Upgraded) != 0 || len(reconciled.Presented) != 0 || len(reconciled.Incompatible) != 0 {
			t.Errorf("Reconcile reported %+v with a rolled-back transaction, want empty Reconciliation", reconciled)
		}
	})
}
