package outbound_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	store "github.com/weiloon1234/Foundry-Go/internal/webhookstore"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/inline"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound/command"
)

// openObserved builds an outbound harness over a prepared pool bound to the
// supplied observers, returning the harness and its isolated schema name.
func openObserved(t *testing.T, attempts uint32, declarations ...lifecycle.Declaration) (harness, string) {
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
	registry, err := migrate.New(append(outbound.Migrations(), outbox.Migrations()...)...)
	if err != nil {
		t.Fatal(err)
	}
	migration := migrate.DefaultPostgresConfig()
	migration.Schema = scope.Schema()
	runner, err := migrate.NewPostgres(db, registry, migration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := harness{db: db, receiver: &receiver{}}
	h.receiver.server = httptest.NewServer(h.receiver)
	t.Cleanup(h.receiver.server.Close)
	address, _ := url.Parse(h.receiver.server.URL)
	port, _ := strconv.Atoi(address.Port())
	clientConfig := httpclient.DefaultConfig("webhooks")
	clientConfig.Destination = httpclient.DestinationPolicy{Mode: httpclient.RestrictedDestinations, Schemes: []httpclient.Scheme{httpclient.HTTP}, Ports: []uint16{uint16(port)}, Networks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	client := newRestrictedClient(t, clientConfig)
	key, err := encryption.GenerateKey("webhooks")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := encryption.NewKeyring("webhooks", key)
	if err != nil {
		t.Fatal(err)
	}
	svcConfig := outbound.DefaultConfig()
	svcConfig.Schema = scope.Schema()
	h.service, err = outbound.New(outbound.Dependencies{DB: db, Keys: keys, Client: client, Clock: clock.System{}}, svcConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.service.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	policy := jobs.DefaultPolicy("webhooks")
	policy.Attempts, policy.Backoff, policy.Jitter = attempts, []time.Duration{time.Millisecond}, 0
	h.job = outbound.DefineDeliveryJob("webhooks.deliver", policy)
	declaration, err := h.job.Declare(h.service)
	if err != nil {
		t.Fatal(err)
	}
	jobRegistry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := inline.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	h.dispatcher, err = jobs.NewDispatcher(backend, jobRegistry, jobs.DefaultDispatchConfig(testkit.Namespace(t)))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("webhooks", h.dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	h.queue, err = h.job.ToOutbox(h.service, producer)
	if err != nil {
		t.Fatal(err)
	}
	return h, scope.Schema()
}

func execInSchema(t *testing.T, db *database.DB, schema string, statements ...string) {
	t.Helper()
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, statement := range statements {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// UpdateEndpoint must return the zero EndpointInfo when its commit is rejected
// and retain the updated EndpointInfo when a late error follows a confirmed commit.
func TestOutboundUpdateEndpointMatchesCommitOutcome(t *testing.T) {
	t.Run("rolled back at commit", func(t *testing.T) {
		h, schema := openObserved(t, 1)
		beforeURL := h.receiver.server.URL + "/before"
		id, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: beforeURL, Events: []outbound.EventType{"invoice.paid"}})
		if err != nil {
			t.Fatal(err)
		}
		execInSchema(t, h.db, schema,
			`CREATE FUNCTION reject_endpoint_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'endpoint update rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_endpoint_update AFTER UPDATE ON foundry_webhook_endpoints DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_endpoint_update()`,
		)

		got, err := h.service.UpdateEndpoint(t.Context(), id, outbound.EndpointOptions{URL: h.receiver.server.URL + "/after", Events: []outbound.EventType{"invoice.paid"}}, false)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("UpdateEndpoint error = %v, want the rolled-back commit rejection", err)
		}
		if !got.ID.IsZero() || got.URL != "" {
			t.Errorf("UpdateEndpoint returned %+v with a rolled-back transaction, want zero EndpointInfo", got)
		}
		stored, err := h.service.Endpoint(t.Context(), id)
		if err != nil || stored.URL != beforeURL || !stored.Active {
			t.Fatalf("stored endpoint after rolled-back update = %+v, %v, want original active endpoint", stored, err)
		}
	})

	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("endpoint after-commit failure")
		decl, err := orm.NewObserver[store.Endpoint]("webhooks.test.endpoint_after_commit").Declare(func() orm.Hooks[store.Endpoint] {
			return orm.Hooks[store.Endpoint]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Endpoint]) error {
				if op == lifecycle.Update && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		h, _ := openObserved(t, 1, decl)
		id, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/before", Events: []outbound.EventType{"invoice.paid"}})
		if err != nil {
			t.Fatal(err)
		}
		afterURL := h.receiver.server.URL + "/after"
		failing.Store(true)
		got, err := h.service.UpdateEndpoint(t.Context(), id, outbound.EndpointOptions{URL: afterURL, Events: []outbound.EventType{"invoice.paid"}}, false)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("UpdateEndpoint error = %v, want the committed update's after-commit failure", err)
		}
		if got.ID != id || got.URL != afterURL || got.Active {
			t.Errorf("UpdateEndpoint returned %+v after confirmed commit + late error, want updated inactive endpoint", got)
		}
	})
}

// RotateSecretWithGrace must return an empty secret when its commit is rejected
// and still return the one-time secret when a late error follows a confirmed commit.
func TestOutboundRotateSecretMatchesCommitOutcome(t *testing.T) {
	t.Run("rolled back at commit", func(t *testing.T) {
		h, schema := openObserved(t, 1)
		id, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
		if err != nil {
			t.Fatal(err)
		}
		execInSchema(t, h.db, schema,
			`CREATE FUNCTION reject_secret_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'secret insert rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_secret_insert AFTER INSERT ON foundry_webhook_secrets DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_secret_insert()`,
		)

		rotated, err := h.service.RotateSecretWithGrace(t.Context(), id, time.Hour)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("RotateSecretWithGrace error = %v, want the rolled-back commit rejection", err)
		}
		if !rotated.IsZero() {
			t.Errorf("RotateSecretWithGrace returned a non-zero secret with a rolled-back transaction, want zero")
		}
	})

	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("secret after-commit failure")
		decl, err := orm.NewObserver[store.Secret]("webhooks.test.secret_after_commit").Declare(func() orm.Hooks[store.Secret] {
			return orm.Hooks[store.Secret]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Secret]) error {
				if op == lifecycle.Create && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		h, _ := openObserved(t, 1, decl)
		id, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
		if err != nil {
			t.Fatal(err)
		}
		failing.Store(true)
		rotated, err := h.service.RotateSecretWithGrace(t.Context(), id, time.Hour)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("RotateSecretWithGrace error = %v, want the committed insert's after-commit failure", err)
		}
		if rotated.IsZero() || !strings.HasPrefix(rotated.Reveal(), "whsec_") {
			t.Errorf("RotateSecretWithGrace dropped the one-time secret after a confirmed commit + late error")
		}
	})
}

// ReplayFailed promises that its count covers committed work only: it must
// report the replayed count when a late error follows a confirmed commit, and 0
// when the transaction rolls back.
func TestOutboundReplayFailedMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("delivery replay after-commit failure")
		decl, err := orm.NewObserver[store.Delivery]("webhooks.test.delivery_after_commit").Declare(func() orm.Hooks[store.Delivery] {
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
		h, _ := openObserved(t, 1, decl)
		endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
		if err != nil {
			t.Fatal(err)
		}
		first := h.send(t, endpoint, "inv_fail_1")
		second := h.send(t, endpoint, "inv_fail_2")
		h.receiver.script(410, 410)
		h.deliver(t, first, 1)
		h.deliver(t, second, 1)
		if row := h.delivery(t, first); row.State != outbound.Failed {
			t.Fatalf("first delivery state = %s, want failed", row.State)
		}

		failing.Store(true)
		count, err := h.queue.ReplayFailed(t.Context(), value.Set(endpoint), 10)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("ReplayFailed error = %v, want the committed replay's after-commit failure", err)
		}
		if count != 2 {
			t.Errorf("ReplayFailed reported %d replayed deliveries after confirmed commit + late error, want 2", count)
		}
		if row := h.delivery(t, first); row.State != outbound.Pending {
			t.Fatalf("first delivery state after confirmed replay = %s, want pending", row.State)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		h, schema := openObserved(t, 1)
		endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
		if err != nil {
			t.Fatal(err)
		}
		id := h.send(t, endpoint, "inv_fail_rollback")
		h.receiver.script(410)
		h.deliver(t, id, 1)
		if row := h.delivery(t, id); row.State != outbound.Failed {
			t.Fatalf("delivery state = %s, want failed", row.State)
		}
		execInSchema(t, h.db, schema,
			`CREATE FUNCTION reject_delivery_replay() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'delivery replay rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_delivery_replay AFTER UPDATE ON foundry_webhook_deliveries DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_delivery_replay()`,
		)

		count, err := h.queue.ReplayFailed(t.Context(), value.Set(endpoint), 10)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("ReplayFailed error = %v, want the rolled-back commit rejection", err)
		}
		if count != 0 {
			t.Errorf("ReplayFailed reported %d with a rolled-back transaction, want 0", count)
		}
		if row := h.delivery(t, id); row.State != outbound.Failed {
			t.Fatalf("delivery state after rolled-back replay = %s, want failed", row.State)
		}
	})
}

// CreateEndpoint returns a one-time signing secret: when its outer commit is
// confirmed before a late error it must preserve both ID and secret so callers
// do not retry and register a duplicate endpoint, and return zero values on rollback.
func TestOutboundCreateEndpointMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("create endpoint after-commit failure")
		decl, err := orm.NewObserver[store.Secret]("webhooks.test.create_secret_after_commit").Declare(func() orm.Hooks[store.Secret] {
			return orm.Hooks[store.Secret]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Secret]) error {
				if op == lifecycle.Create && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		h, _ := openObserved(t, 1, decl)
		failing.Store(true)
		id, signing, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/created", Events: []outbound.EventType{"invoice.paid"}})
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("CreateEndpoint error = %v, want the committed create's after-commit failure", err)
		}
		if id.IsZero() || signing.IsZero() || !strings.HasPrefix(signing.Reveal(), "whsec_") {
			t.Errorf("CreateEndpoint returned id=%s secret_zero=%v after confirmed commit + late error, want committed ID and secret", id, signing.IsZero())
		}
		stored, err := h.service.Endpoint(t.Context(), id)
		if err != nil || stored.URL != h.receiver.server.URL+"/created" {
			t.Fatalf("stored endpoint after confirmed create = %+v, %v", stored, err)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		h, schema := openObserved(t, 1)
		execInSchema(t, h.db, schema,
			`CREATE FUNCTION reject_endpoint_create() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'endpoint create rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_endpoint_create AFTER INSERT ON foundry_webhook_endpoints DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_endpoint_create()`,
		)

		id, signing, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/rejected", Events: []outbound.EventType{"invoice.paid"}})
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("CreateEndpoint error = %v, want the rolled-back commit rejection", err)
		}
		if !id.IsZero() || !signing.IsZero() {
			t.Errorf("CreateEndpoint returned id=%s secret_zero=%v on rollback, want zero ID and secret", id, signing.IsZero())
		}
		listed, err := h.service.Endpoints(t.Context(), outbound.EndpointID{}, 10)
		if err != nil || len(listed) != 0 {
			t.Fatalf("endpoints after rolled-back create = %d, %v, want 0", len(listed), err)
		}
	})

	t.Run("canceled before callback runs", func(t *testing.T) {
		h, _ := openObserved(t, 1)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()

		id, signing, err := h.service.CreateEndpoint(canceled, outbound.EndpointOptions{URL: h.receiver.server.URL + "/canceled", Events: []outbound.EventType{"invoice.paid"}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CreateEndpoint error = %v, want context.Canceled", err)
		}
		if !id.IsZero() || !signing.IsZero() {
			t.Errorf("CreateEndpoint returned id=%s secret_zero=%v before callback ran, want zero ID and secret", id, signing.IsZero())
		}
		listed, err := h.service.Endpoints(t.Context(), outbound.EndpointID{}, 10)
		if err != nil || len(listed) != 0 {
			t.Fatalf("endpoints after pre-callback cancel = %d, %v, want 0", len(listed), err)
		}
	})
}

// webhooks replay --failed must emit the confirmed replayed count before
// returning a post-commit error in both text and JSON formats.
func TestOutboundReplayFailedCommandPrintsConfirmedCountOnLateError(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var failing atomic.Bool
			cause := errors.New("replay command after-commit failure")
			decl, err := orm.NewObserver[store.Delivery]("webhooks.test.command_replay_after_commit").Declare(func() orm.Hooks[store.Delivery] {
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
			h, _ := openObserved(t, 1, decl)
			endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
			if err != nil {
				t.Fatal(err)
			}
			first := h.send(t, endpoint, "inv_cmd_1")
			second := h.send(t, endpoint, "inv_cmd_2")
			h.receiver.script(410, 410)
			h.deliver(t, first, 1)
			h.deliver(t, second, 1)

			cmd, err := command.Parse([]string{"webhooks", "replay", "--failed", "--endpoint", endpoint.String(), "--format", format}, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			failing.Store(true)
			err = cmd.Run(t.Context(), h.queue, &out)
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("command.Run error = %v, want after-commit failure", err)
			}
			if format == "text" {
				if out.String() != "replayed=2\n" {
					t.Errorf("text output = %q, want %q", out.String(), "replayed=2\n")
				}
			} else {
				var decoded map[string]int
				if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded["replayed"] != 2 || len(decoded) != 1 {
					t.Errorf("json output = %q (err %v), want {\"replayed\":2}", out.String(), err)
				}
			}
		})
	}
}

// PruneDeliveries uses orm.DeleteAll (which skips ORM observers), so this
// verifies the rolled-back direction via a deferred constraint trigger.
func TestOutboundPruneDeliveriesReportsZeroWhenCommitIsRejected(t *testing.T) {
	h, schema := openObserved(t, 1)
	endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/prune"})
	if err != nil {
		t.Fatal(err)
	}
	id := h.send(t, endpoint, "inv_prune")
	h.receiver.script(200)
	h.deliver(t, id, 0)
	if row := h.delivery(t, id); row.State != outbound.Succeeded {
		t.Fatalf("delivery state = %s, want succeeded", row.State)
	}
	// Fixture age and deferred trigger setup only, in this test's isolated schema.
	execInSchema(t, h.db, schema,
		`UPDATE foundry_webhook_deliveries SET updated_at = updated_at - interval '2 hours' WHERE id = '`+id.String()+`'`,
		`CREATE FUNCTION reject_delivery_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'delivery prune rejected at commit' USING ERRCODE = '23505'; END $$`,
		`CREATE CONSTRAINT TRIGGER reject_delivery_prune AFTER DELETE ON foundry_webhook_deliveries DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_delivery_prune()`,
	)

	deleted, err := h.service.PruneDeliveries(t.Context(), time.Hour, 10)
	var failure *database.Error
	if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("PruneDeliveries error = %v, want the rolled-back commit rejection", err)
	}
	if deleted != 0 {
		t.Errorf("PruneDeliveries reported %d deleted deliveries with a rolled-back transaction, want 0", deleted)
	}
	if row := h.delivery(t, id); row.State != outbound.Succeeded {
		t.Fatalf("delivery after rolled-back prune = %+v, want still present", row)
	}
}
