package command_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	store "github.com/weiloon1234/Foundry-Go/internal/notificationstore"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/notifications"
	notificationcommand "github.com/weiloon1234/Foundry-Go/notifications/command"
	"github.com/weiloon1234/Foundry-Go/secret"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

type Member struct{ ID int64 }

func (m Member) FoundryReference() model.Reference[Member, int64] {
	return model.NewReference[Member]("notification_members", m.ID, codec.Signed[int64]())
}
func (m Member) FoundryIdentity() (model.Identity, error) { return m.FoundryReference().Identity() }

type Input struct {
	Text string `json:"text"`
}

type InboxData struct {
	Text string `json:"text"`
}

func textSchema[T any]() contract.JSON[T] {
	typ := reflect.TypeFor[T]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSON[T](contract.Schema{Root: id, Types: []contract.Type{
		{ID: id, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "text", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
}

type cmdTransport func(context.Context, notifications.DeliveryID, InboxData) (notifications.Outcome, error)

func (f cmdTransport) Deliver(ctx context.Context, id notifications.DeliveryID, data InboxData) (notifications.Outcome, error) {
	return f(ctx, id, data)
}

func openCommandManager(t *testing.T, failing *atomic.Bool, cause error) (*notifications.Manager, *database.DB, string, notifications.DeliveryID) {
	t.Helper()
	provider := auth.DefineProvider("notification.members", Member{}.FoundryReference(), func(_ context.Context, key int64) (value.Optional[Member], error) {
		return value.Set(Member{ID: key}), nil
	}, func(context.Context, Member) (bool, error) { return true, nil })
	strategy := auth.DefineStrategy("bearer", func(context.Context, secret.String) (value.Optional[auth.Proof[Member, int64]], error) {
		return value.Optional[auth.Proof[Member, int64]]{}, nil
	})
	guard := auth.DefineGuard("notification.web", provider, strategy)
	recipient := notifications.DefineRecipient("members", provider, guard, func(context.Context, Member, notifications.Name, notifications.ChannelID) (bool, error) {
		return true, nil
	})
	channel := notifications.Custom("custom", textSchema[InboxData](), func(_ context.Context, _ Member, _ notifications.DeliveryContext, p Input) (InboxData, error) {
		return InboxData{Text: p.Text}, nil
	}, cmdTransport(func(context.Context, notifications.DeliveryID, InboxData) (notifications.Outcome, error) {
		return notifications.Unknown, nil
	}))
	binding := notifications.Bind(notifications.Define("invoice.sent", 1, textSchema[Input]()), recipient, channel)
	registry, err := notifications.NewRegistry(binding.Registration())
	if err != nil {
		t.Fatal(err)
	}
	pending, err := binding.Capture(t.Context(), Member{ID: 1}.FoundryReference(), Input{Text: "invoice"}, notifications.ID[Member]{})
	if err != nil {
		t.Fatal(err)
	}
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
	if failing != nil {
		decl, err := orm.NewObserver[store.Delivery]("notifications.command.test.after_commit").Declare(func() orm.Hooks[store.Delivery] {
			return orm.Hooks[store.Delivery]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Delivery]) error {
				if op == lifecycle.Update && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		observers, err := lifecycle.NewObservers(decl)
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
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+scope.Schema()+`"`); err != nil {
			return err
		}
		for _, migration := range notifications.Migrations() {
			for _, statement := range migration.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg := notifications.DefaultConfig()
	cfg.Schema = scope.Schema()
	manager, err := notifications.New(db, registry, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if report, err := pending.Send(t.Context(), manager); err == nil || len(report.Channels) != 1 || report.Channels[0].State != notifications.Uncertain {
		t.Fatalf("expected uncertain delivery: %+v %v", report, err)
	}
	listed, err := manager.Deliveries(t.Context(), notifications.Uncertain, 10, notifications.DeliveryID{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("uncertain delivery not listed: %+v %v", listed, err)
	}
	return manager, db, scope.Schema(), listed[0].ID
}

// notifications resolve must print the confirmed resolution before returning a
// post-commit error (both text and JSON) and print nothing on a rolled-back error.
func TestNotificationResolveCommandPrintsConfirmedChangeOnLateError(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run("confirmed_"+format, func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			cause := errors.New("resolve command after-commit failure")
			manager, _, _, id := openCommandManager(t, &failing, cause)
			cmd, err := notificationcommand.Parse([]string{"notifications", "resolve", "--id", id.String(), "--expect", "uncertain", "--as", "resend", "--format", format}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			failing.Store(true)
			err = cmd.Run(t.Context(), manager, &out)
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("command.Run error = %v, want after-commit failure", err)
			}
			if format == "text" {
				want := id.String() + "\tchanged=true\n"
				if out.String() != want {
					t.Errorf("text output = %q, want %q", out.String(), want)
				}
			} else {
				var decoded struct {
					ID      string `json:"id"`
					Changed bool   `json:"changed"`
				}
				if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.ID != id.String() || !decoded.Changed {
					t.Errorf("json output = %q (err %v), want changed=true for %s", out.String(), err, id.String())
				}
			}
		})
	}

	t.Run("rolled_back_prints_nothing", func(t *testing.T) {
		t.Parallel()
		manager, db, schema, id := openCommandManager(t, nil, nil)
		if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
				return err
			}
			for _, statement := range []string{
				`CREATE FUNCTION reject_cmd_resolve() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'resolve rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_cmd_resolve AFTER UPDATE ON foundry_notification_deliveries DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_cmd_resolve()`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		cmd, err := notificationcommand.Parse([]string{"notifications", "resolve", "--id", id.String(), "--expect", "uncertain", "--as", "resend", "--format", "json"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = cmd.Run(t.Context(), manager, &out)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("command.Run error = %v, want rolled-back commit rejection", err)
		}
		if out.Len() != 0 {
			t.Errorf("output on rolled-back resolve = %q, want empty", out.String())
		}
	})
}
