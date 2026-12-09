package metadata

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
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
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/model"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func openObservedMetadata(t *testing.T, declarations ...lifecycle.Declaration) extensiontest.Fixture {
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

// Key.Forget, DeleteAll and Rescope must report their change beside a late
// error that confirms the outer commit, and report false/0/empty on rollback.
func TestMetadataMutationsAndRescopeMatchCommitOutcome(t *testing.T) {
	owner := extensiontest.Members
	ref1 := extensions.ORMIdentity(owner).Reference(1)

	t.Run("forget committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("metadata forget after-commit failure")
		decl, err := orm.NewObserver[store.Meta]("metadata.test.forget_after_commit").Declare(func() orm.Hooks[store.Meta] {
			return orm.Hooks[store.Meta]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Meta]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedMetadata(t, decl)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, ref1, "dark"); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		removed, err := theme.Forget(t.Context(), m, ref1)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Forget error = %v, want the committed delete's after-commit failure", err)
		}
		if !removed {
			t.Errorf("Forget reported false after confirmed commit + late error, want true")
		}
		if got, err := theme.Get(t.Context(), m, ref1); err != nil || got.IsSet() {
			t.Fatalf("Get after confirmed Forget = %v, %v, want absent", got, err)
		}
	})

	t.Run("forget and deleteAll rolled back at commit", func(t *testing.T) {
		f := openObservedMetadata(t)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		mode := Define(owner, "mode", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration(), mode.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, ref1, "dark"); err != nil {
			t.Fatal(err)
		}
		if err := mode.Set(t.Context(), m, ref1, "compact"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_meta_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'metadata delete rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_meta_delete AFTER DELETE ON foundry_model_metadata DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_meta_delete()`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := theme.Forget(t.Context(), m, ref1)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Forget error = %v, want rolled-back commit rejection", err)
		}
		if removed {
			t.Errorf("Forget reported true on rollback, want false")
		}

		count, err := DeleteAll(t.Context(), m, owner, ref1)
		failure = nil
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("DeleteAll error = %v, want rolled-back commit rejection", err)
		}
		if count != 0 {
			t.Errorf("DeleteAll reported %d on rollback, want 0", count)
		}
		if all, err := All(t.Context(), m, owner, ref1); err != nil || len(all) != 2 {
			t.Fatalf("metadata after rolled-back deletes = %d, %v, want 2", len(all), err)
		}
	})

	t.Run("deleteAll committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("metadata deleteAll after-commit failure")
		decl, err := orm.NewObserver[store.Meta]("metadata.test.delete_all_after_commit").Declare(func() orm.Hooks[store.Meta] {
			return orm.Hooks[store.Meta]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Meta]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedMetadata(t, decl)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		mode := Define(owner, "mode", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration(), mode.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, ref1, "dark"); err != nil {
			t.Fatal(err)
		}
		if err := mode.Set(t.Context(), m, ref1, "compact"); err != nil {
			t.Fatal(err)
		}

		failing.Store(true)
		count, err := DeleteAll(t.Context(), m, owner, ref1)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("DeleteAll error = %v, want the committed delete's after-commit failure", err)
		}
		if count != 2 {
			t.Errorf("DeleteAll reported %d after confirmed commit + late error, want 2", count)
		}
		if all, err := All(t.Context(), m, owner, ref1); err != nil || len(all) != 0 {
			t.Fatalf("metadata after confirmed DeleteAll = %d, %v, want 0", len(all), err)
		}
	})

	t.Run("rescope committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("metadata rescope after-commit failure")
		decl, err := orm.NewObserver[store.Meta]("metadata.test.rescope_after_commit").Declare(func() orm.Hooks[store.Meta] {
			return orm.Hooks[store.Meta]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Meta]) error {
				if op == lifecycle.Create && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedMetadata(t, decl)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, ref1, "dark"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `ALTER TABLE extension_members RENAME TO extension_people`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		renamed := extensions.DefineORMOwner("members", extensiontest.MemberIdentity("extension_people"), extensions.OwnerOptions{PreviousModels: []string{"extension_members"}})
		renamedTheme := Define(renamed, "theme", 1, contract.StringJSON[string]())
		rm, err := New(renamedStore(t, f, renamed), renamedTheme.Registration())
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
		if got, err := renamedTheme.Get(t.Context(), rm, extensions.ORMIdentity(renamed).Reference(1)); err != nil || !got.IsSet() {
			t.Fatalf("Get after confirmed Rescope = %v, %v, want present", got, err)
		}
	})

	t.Run("rescope rolled back at commit", func(t *testing.T) {
		f := openObservedMetadata(t)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, ref1, "dark"); err != nil {
			t.Fatal(err)
		}
		if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			for _, statement := range []string{
				`ALTER TABLE extension_members RENAME TO extension_people`,
				`CREATE FUNCTION reject_meta_rescope() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'metadata rescope rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_meta_rescope AFTER INSERT ON foundry_model_metadata DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_meta_rescope()`,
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
		renamedTheme := Define(renamed, "theme", 1, contract.StringJSON[string]())
		rm, err := New(renamedStore(t, f, renamed), renamedTheme.Registration())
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
		cause := errors.New("metadata pruneOrphans after-commit failure")
		decl, err := orm.NewObserver[store.Meta]("metadata.test.prune_orphans_after_commit").Declare(func() orm.Hooks[store.Meta] {
			return orm.Hooks[store.Meta]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Meta]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openObservedMetadata(t, decl)
		theme := Define(owner, "theme", 1, contract.StringJSON[string]())
		m, err := New(f.Store, theme.Registration())
		if err != nil {
			t.Fatal(err)
		}
		if err := theme.Set(t.Context(), m, extensions.ORMIdentity(owner).Reference(2), "dark"); err != nil {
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

// ValueHandle.ForgetIn runs inside a savepoint via Join: if restoring the
// savepoint's search_path fails after the delete ran, the savepoint rolls back
// and ForgetIn must return false beside the error.
func TestMetadataForgetInReturnsFalseWhenSavepointRestoreFails(t *testing.T) {
	var armed atomic.Bool
	cause := errors.New("injected savepoint restore failure")
	f := extensiontest.OpenWithConnector(t, Migrations(), func(base driver.Connector) driver.Connector {
		return failRestoreConnector{Connector: base, armed: &armed, cause: cause}
	})
	owner := extensiontest.Members
	slot := ValueOf(owner, "theme", Spec[string]{JSON: contract.StringJSON[string]()}, contract.JSON[string]{}, extensions.SlotBinding[extensiontest.Member, int64, Value[string]]{
		Field: "Theme",
		Reference: func(m extensiontest.Member) model.Reference[extensiontest.Member, int64] {
			return extensions.ORMIdentity(owner).Reference(m.ID)
		},
		Get: func(extensiontest.Member) Value[string] { return Value[string]{} },
		Set: func(m extensiontest.Member, _ Value[string]) extensiontest.Member { return m },
	})
	m, err := New(f.Store, slot.Registration())
	if err != nil {
		t.Fatal(err)
	}
	bound := slot.From(m)
	member := extensiontest.Member{ID: 1}
	if err := bound.Save(t.Context(), member, "dark"); err != nil {
		t.Fatal(err)
	}

	var removed bool
	var forgetErr error
	if err := f.DB.Transaction(t.Context(), func(tx *database.Tx) error {
		armed.Store(true)
		removed, forgetErr = bound.ForgetIn(t.Context(), tx, member)
		// Commit the outer transaction to verify the savepoint itself rolled back.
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
	if all, err := All(t.Context(), m, owner, extensions.ORMIdentity(owner).Reference(1)); err != nil || len(all) != 1 {
		t.Fatalf("metadata after rolled-back ForgetIn savepoint = %d, %v, want 1", len(all), err)
	}
}
