package translations

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/i18n"
	store "github.com/weiloon1234/Foundry-Go/internal/extensionstore"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/model"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func openObservedTranslations(t *testing.T, declarations ...lifecycle.Declaration) extensiontest.Fixture {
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
	return extensiontest.Fixture{DB: db, Store: extStore, Schema: scope.Schema(), Queries: &atomic.Int64{}}
}

func renamedTranslationStore(t *testing.T, f extensiontest.Fixture, owner extensions.Owner[extensiontest.Member, int64]) *extensions.Store {
	t.Helper()
	registry, err := extensions.NewRegistry(owner.Registration())
	if err != nil {
		t.Fatal(err)
	}
	config := extensions.DefaultConfig()
	config.Schema = f.Schema
	s, err := extensions.New(f.DB, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}

// Field.Forget and Rescope test both directions (after-commit observer failure
// and deferred trigger rollback); Field.Clear and DeleteAll use rows.DeleteUsing
// (which skips ORM observers), so their rolled-back direction is verified via
// deferred constraint trigger.
func TestTranslationsMutationsAndRescopeMatchCommitOutcome(t *testing.T) {
	owner := extensiontest.Members
	ref1 := extensions.ORMIdentity(owner).Reference(1)

	t.Run("forget committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("translation forget after-commit failure")
		decl, err := orm.NewObserver[store.Translation]("translations.test.forget_after_commit").Declare(func() orm.Hooks[store.Translation] {
			return orm.Hooks[store.Translation]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Translation]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedTranslations(t, decl)
		name := Define(owner, "name", Options{MaxBytes: 100})
		m, err := New(f.Store, testLocales(t), name.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := name.Set(t.Context(), m, ref1, "en", "English"); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		removed, err := name.Forget(t.Context(), m, ref1, "en")
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Forget error = %v, want the committed delete's after-commit failure", err)
		}
		if !removed {
			t.Errorf("Forget reported false after confirmed commit + late error, want true")
		}
		if got, err := name.Get(t.Context(), m, ref1, "en"); err != nil || got.IsSet() {
			t.Fatalf("Get after confirmed Forget = %v, %v, want absent", got, err)
		}
	})

	t.Run("forget, clear and deleteAll rolled back at commit", func(t *testing.T) {
		f := openObservedTranslations(t)
		name := Define(owner, "name", Options{MaxBytes: 100})
		bio := Define(owner, "bio", Options{MaxBytes: 100})
		m, err := New(f.Store, testLocales(t), name.Registration(), bio.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := Set(t.Context(), m, ref1, name.SetValue("en", "English"), name.SetValue("ms", "Melayu"), bio.SetValue("en", "Bio")); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_translation_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'translation delete rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_translation_delete AFTER DELETE ON foundry_model_translations DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_translation_delete()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := name.Forget(t.Context(), m, ref1, "en")
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Forget error = %v, want rolled-back commit rejection", err)
		}
		if removed {
			t.Errorf("Forget reported true on rollback, want false")
		}

		cleared, err := name.Clear(t.Context(), m, ref1)
		failure = nil
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Clear error = %v, want rolled-back commit rejection", err)
		}
		if cleared != 0 {
			t.Errorf("Clear reported %d on rollback, want 0", cleared)
		}

		deleted, err := DeleteAll(t.Context(), m, owner, ref1)
		failure = nil
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("DeleteAll error = %v, want rolled-back commit rejection", err)
		}
		if deleted != 0 {
			t.Errorf("DeleteAll reported %d on rollback, want 0", deleted)
		}
		if all, err := All(t.Context(), m, owner, ref1); err != nil || len(all) != 3 {
			t.Fatalf("translations after rolled-back deletes = %d, %v, want 3", len(all), err)
		}
	})

	t.Run("rescope committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("translation rescope after-commit failure")
		decl, err := orm.NewObserver[store.Translation]("translations.test.rescope_after_commit").Declare(func() orm.Hooks[store.Translation] {
			return orm.Hooks[store.Translation]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Translation]) error {
				if op == lifecycle.Create && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedTranslations(t, decl)
		name := Define(owner, "name", Options{MaxBytes: 100})
		m, err := New(f.Store, testLocales(t), name.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := name.Set(t.Context(), m, ref1, "en", "English"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `ALTER TABLE extension_members RENAME TO extension_people`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		renamed := extensions.DefineORMOwner("members", extensiontest.MemberIdentity("extension_people"), extensions.OwnerOptions{PreviousModels: []string{"extension_members"}})
		renamedName := Define(renamed, "name", Options{MaxBytes: 100})
		rm, err := New(renamedTranslationStore(t, f, renamed), testLocales(t), renamedName.Registration())
		if err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		page, err := Rescope(t.Context(), rm, "members", Cursor{}, 10)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Rescope error = %v, want the committed rescope's after-commit failure", err)
		}
		if len(page.Rows) != 1 {
			t.Errorf("Rescope reported %d moved rows after confirmed commit + late error, want 1", len(page.Rows))
		}
		if got, err := renamedName.Get(t.Context(), rm, extensions.ORMIdentity(renamed).Reference(1), "en"); err != nil || !got.IsSet() {
			t.Fatalf("Get after confirmed Rescope = %v, %v, want present", got, err)
		}
	})

	t.Run("rescope rolled back at commit", func(t *testing.T) {
		f := openObservedTranslations(t)
		name := Define(owner, "name", Options{MaxBytes: 100})
		m, err := New(f.Store, testLocales(t), name.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := name.Set(t.Context(), m, ref1, "en", "English"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`ALTER TABLE extension_members RENAME TO extension_people`,
				`CREATE FUNCTION reject_translation_rescope() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'translation rescope rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_translation_rescope AFTER INSERT ON foundry_model_translations DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_translation_rescope()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		renamed := extensions.DefineORMOwner("members", extensiontest.MemberIdentity("extension_people"), extensions.OwnerOptions{PreviousModels: []string{"extension_members"}})
		renamedName := Define(renamed, "name", Options{MaxBytes: 100})
		rm, err := New(renamedTranslationStore(t, f, renamed), testLocales(t), renamedName.Registration())
		if err != nil {
			t.Fatal(err)
		}

		page, err := Rescope(t.Context(), rm, "members", Cursor{}, 10)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Rescope error = %v, want rolled-back commit rejection", err)
		}
		if len(page.Rows) != 0 {
			t.Errorf("Rescope reported %d moved rows on rollback, want 0", len(page.Rows))
		}
	})

	t.Run("pruneOrphans committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("translations pruneOrphans after-commit failure")
		decl, err := orm.NewObserver[store.Translation]("translations.test.prune_orphans_after_commit").Declare(func() orm.Hooks[store.Translation] {
			return orm.Hooks[store.Translation]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Translation]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedTranslations(t, decl)
		name := Define(owner, "name", Options{MaxBytes: 100})
		m, err := New(f.Store, testLocales(t), name.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := name.Set(t.Context(), m, extensions.ORMIdentity(owner).Reference(2), "en", "Orphan"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id = 2`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		page, err := InspectOrphans(t.Context(), m, owner.Name(), Cursor{}, 10)
		if err != nil || len(page.Orphans) != 1 {
			t.Fatalf("InspectOrphans = %+v, %v, want 1 orphan", page, err)
		}

		failing.Store(true)
		pruned, err := PruneOrphans(t.Context(), m, owner.Name(), []string{page.Orphans[0].Key})
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("PruneOrphans error = %v, want committed after-commit failure", err)
		}
		if pruned != 1 {
			t.Errorf("PruneOrphans reported %d after confirmed commit + late error, want 1", pruned)
		}
		after, err := InspectOrphans(t.Context(), m, owner.Name(), Cursor{}, 10)
		if err != nil || len(after.Orphans) != 0 {
			t.Fatalf("InspectOrphans after confirmed PruneOrphans = %+v, %v, want 0", after, err)
		}
	})
}

type failRestoreConnector struct {
	driver.Connector
	armed *atomic.Bool
	cause error
}

func (c failRestoreConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &failRestoreConn{Conn: conn, armed: c.armed, cause: c.cause}, nil
}

type failRestoreConn struct {
	driver.Conn
	armed *atomic.Bool
	cause error
}

func (c *failRestoreConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "set_config('search_path'") && c.armed.CompareAndSwap(true, false) {
		return nil, c.cause
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c *failRestoreConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *failRestoreConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}
func (c *failRestoreConn) Ping(ctx context.Context) error { return c.Conn.(driver.Pinger).Ping(ctx) }
func (c *failRestoreConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}
func (c *failRestoreConn) IsValid() bool {
	if r, ok := c.Conn.(driver.Validator); ok {
		return r.IsValid()
	}
	return true
}
func (c *failRestoreConn) CheckNamedValue(v *driver.NamedValue) error {
	if r, ok := c.Conn.(driver.NamedValueChecker); ok {
		return r.CheckNamedValue(v)
	}
	return driver.ErrSkip
}

// TextHandle.ForgetIn and ClearIn run inside a savepoint via Join: if restoring
// the savepoint's search_path fails after the delete ran, the savepoint rolls
// back and both must return zero values beside the error.
func TestTranslationsForgetInAndClearInReturnZeroWhenSavepointRestoreFails(t *testing.T) {
	var armed atomic.Bool
	cause := errors.New("injected savepoint restore failure")
	f := extensiontest.OpenWithConnector(t, Migrations(), func(base driver.Connector) driver.Connector {
		return failRestoreConnector{Connector: base, armed: &armed, cause: cause}
	})
	owner := extensiontest.Members
	slot := TextOf(owner, "name", Options{MaxBytes: 100}, extensions.SlotBinding[extensiontest.Member, int64, Text]{
		Field: "Name",
		Reference: func(m extensiontest.Member) model.Reference[extensiontest.Member, int64] {
			return extensions.ORMIdentity(owner).Reference(m.ID)
		},
		Get: func(extensiontest.Member) Text { return Text{} },
		Set: func(m extensiontest.Member, _ Text) extensiontest.Member { return m },
	})
	m, err := New(f.Store, testLocales(t), slot.Registration())
	if err != nil {
		t.Fatal(err)
	}
	bound := slot.From(m)
	member := extensiontest.Member{ID: 1}
	ref1 := extensions.ORMIdentity(owner).Reference(1)
	if err := bound.Sync(t.Context(), member, map[i18n.LocaleID]string{"en": "English", "ms": "Melayu"}); err != nil {
		t.Fatal(err)
	}

	var removed bool
	var forgetErr error
	if err := f.DB.Transaction(t.Context(), func(tx *database.Tx) error {
		armed.Store(true)
		removed, forgetErr = bound.ForgetIn(t.Context(), tx, member, "en")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(forgetErr, cause) {
		t.Fatalf("ForgetIn error = %v, want %v", forgetErr, cause)
	}
	if removed {
		t.Errorf("ForgetIn reported removed=true after savepoint rollback, want false")
	}

	var cleared int
	var clearErr error
	if err := f.DB.Transaction(t.Context(), func(tx *database.Tx) error {
		armed.Store(true)
		cleared, clearErr = bound.ClearIn(t.Context(), tx, member)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(clearErr, cause) {
		t.Fatalf("ClearIn error = %v, want %v", clearErr, cause)
	}
	if cleared != 0 {
		t.Errorf("ClearIn reported cleared=%d after savepoint rollback, want 0", cleared)
	}
	if all, err := All(t.Context(), m, owner, ref1); err != nil || len(all) != 2 {
		t.Fatalf("translations after rolled-back savepoints = %d, %v, want 2", len(all), err)
	}
}
