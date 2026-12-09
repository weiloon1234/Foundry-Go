package attachments

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/imaging"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func openObservedAttachments(t *testing.T, declarations ...lifecycle.Declaration) attachmentFixture {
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
	owners, err := extensions.NewRegistry(extensiontest.Members.Registration(), extensiontest.Others.Registration(), extensiontest.Products.Registration())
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
		for _, table := range []string{"extension_members", "extension_others"} {
			if _, err := tx.Exec(ctx, `CREATE TABLE `+table+` (id bigint PRIMARY KEY,deleted_at timestamptz)`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO `+table+` (id) SELECT generate_series(1,20)`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE extension_products (sku text PRIMARY KEY)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO extension_products (sku) VALUES ('shirt:蓝/L'),('another')`); err != nil {
			return err
		}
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
	f := attachmentFixture{
		Fixture:   extensiontest.Fixture{DB: db, Store: extStore, Schema: scope.Schema(), Queries: &atomic.Int64{}},
		localRoot: t.TempDir(),
	}
	backend, err := local.Open(t.Context(), local.DefaultConfig(f.localRoot))
	if err != nil {
		t.Fatal(err)
	}
	f.backend = &controlledBackend{Backend: backend}
	f.disk, err = testDisk.Bind(f.backend, storage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.disk.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	})
	f.registry, err = storage.NewRegistry(f.disk)
	if err != nil {
		t.Fatal(err)
	}
	f.image, err = imaging.New(imaging.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.image.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	f.locales, err = i18n.NewLocaleSet("en", "en", "fr", "ms")
	if err != nil {
		t.Fatal(err)
	}
	f.manager, err = New(Dependencies{Store: f.Store, Disks: f.registry, Image: f.image, Locales: f.locales}, DefaultConfig(), testSingle.Registration(), testMultiple.Registration(), testLocalized.Registration(), testOther.Registration())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.manager.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return f
}

// PruneOrphans relies on extensionmaintenance.Prune's count when its outer
// commit is confirmed before a late failure: Affected must match the retired
// rows instead of reporting Published with Affected=0, and stay 0 on rollback.
func TestPostgresAttachmentPruneOrphansMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("orphan prune after-commit failure")
		decl, err := orm.NewObserver[store.File]("attachments.test.orphan_after_commit").Declare(func() orm.Hooks[store.File] {
			return orm.Hooks[store.File]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.File]) error {
				if op == lifecycle.Update && failing.CompareAndSwap(true, false) {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedAttachments(t, decl)
		orphan := addText(t, f, testSingle, member(t, 2), "orphan")
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id = 2`)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		result, err := f.manager.PruneOrphans(t.Context(), extensiontest.Members.Name(), []OperationID{orphan.Operation}, nil)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("PruneOrphans error = %v, want the committed prune's after-commit failure", err)
		}
		if result.Publication != Published || result.Affected != 1 {
			t.Errorf("PruneOrphans result = %+v, want Publication=Published and Affected=1", result)
		}
		if got := journal(t, f, orphan.Operation).State; got != string(Cleaned) {
			t.Fatalf("journal state after confirmed orphan prune = %s, want cleaned", got)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		f := openAttachments(t)
		orphan := addText(t, f, testSingle, member(t, 2), "orphan")
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id = 2`); err != nil {
				return err
			}
			for _, statement := range []string{
				`CREATE FUNCTION reject_orphan_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'orphan prune rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_orphan_prune AFTER UPDATE ON foundry_attachments DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.state = '` + string(CleanupPending) + `') EXECUTE FUNCTION reject_orphan_prune()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		result, err := f.manager.PruneOrphans(t.Context(), extensiontest.Members.Name(), []OperationID{orphan.Operation}, nil)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("PruneOrphans error = %v, want the rolled-back commit rejection", err)
		}
		if result.Publication != 0 || result.Affected != 0 {
			t.Errorf("PruneOrphans result = %+v with rolled-back transaction, want zero publication and Affected=0", result)
		}
		if got := journal(t, f, orphan.Operation).State; got != string(Ready) {
			t.Fatalf("journal state after rolled-back orphan prune = %s, want ready", got)
		}
	})

	t.Run("after-commit error carrying a conflicting rolled-back database outcome", func(t *testing.T) {
		var failing atomic.Bool
		var dbRef atomic.Pointer[database.DB]
		decl, err := orm.NewObserver[store.File]("attachments.test.orphan_conflicting_outcome").Declare(func() orm.Hooks[store.File] {
			return orm.Hooks[store.File]{AfterCommit: func(ctx context.Context, op lifecycle.Operation, _ orm.Changes[store.File]) error {
				if op == lifecycle.Update && failing.CompareAndSwap(true, false) {
					return dbRef.Load().Transaction(ctx, func(tx *database.Tx) error {
						_, err := tx.Exec(ctx, `SELECT 1/0`)
						return err
					})
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedAttachments(t, decl)
		dbRef.Store(f.DB)
		orphan := addText(t, f, testSingle, member(t, 2), "orphan-conflict")
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id = 2`)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		result, err := f.manager.PruneOrphans(t.Context(), extensiontest.Members.Name(), []OperationID{orphan.Operation}, nil)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, database.DivisionByZero) {
			t.Fatalf("PruneOrphans error = %v, want after-commit error wrapping rolled-back division-by-zero", err)
		}
		if result.Publication != PublicationUnknown || result.Affected != 0 {
			t.Errorf("PruneOrphans result = %+v, want PublicationUnknown and Affected=0 when outcomes disagree", result)
		}
		// Cleanup must not run when publication is conservatively marked unknown.
		if got := journal(t, f, orphan.Operation).State; got != string(CleanupPending) {
			t.Fatalf("journal state after conservative unknown publication = %s, want cleanup", got)
		}
	})
}
