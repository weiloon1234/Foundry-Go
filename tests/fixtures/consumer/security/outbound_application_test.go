package security

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/outbox"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound"
)

// The application's worker sends the webhook, and a delivery whose job gave up is
// recorded as failed.
func TestPostgresConfiguredApplicationDeliversWebhooks(t *testing.T) {
	scope := pgtest.Isolate(t)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/down" {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(receiver.Close)
	address, err := url.Parse(receiver.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(address.Port(), 10, 16)
	if err != nil {
		t.Fatal(err)
	}

	s := application.DefaultSettings()
	s.HTTP.Enabled = false
	key, err := encryption.GenerateKey("billing")
	if err != nil {
		t.Fatal(err)
	}
	s.Encryption.KeyID, s.Encryption.Key = "billing", key.Secret()
	db := infrastructure.DefaultConnectionSettings()
	db.Primary = infrastructure.PostgreSQLSettingsFromConfig(scope.Config())
	s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": db}
	client := infrastructure.DefaultHTTPClientSettings("webhooks")
	client.Config.Destination = httpclient.DestinationPolicy{Mode: httpclient.RestrictedDestinations, Schemes: []httpclient.Scheme{httpclient.HTTP}, Ports: []uint16{uint16(port)}, Networks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	s.Services.HTTPClients.Default, s.Services.HTTPClients.Clients = "webhooks", infrastructure.HTTPClients{"webhooks": client}
	s.Services.Jobs.Connections = infrastructure.JobConnections{"default": infrastructure.DefaultJobConnectionSettings()}
	s.Worker.Enabled, s.Worker.Config.PollInterval = true, 5*time.Millisecond
	s.Worker.Config.Queues = []jobs.Subscription{{Queue: "webhooks", Weight: 1}}

	config := outbound.DefaultConfig()
	config.Schema = scope.Schema()
	builder := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))).
		Migrations(infrastructure.MigrationTarget{Schema: scope.Schema(), Definitions: outbox.Migrations()})
	app, err := ConfigureWebhooks(builder, "default", config).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var definitions []migrate.Definition
	for _, target := range app.Migrations() {
		definitions = append(definitions, target.Definitions...)
	}
	registry, err := migrate.New(definitions...)
	if err != nil {
		t.Fatal(err)
	}
	migration := migrate.DefaultPostgresConfig()
	migration.Schema = scope.Schema()
	runner, err := migrate.NewPostgres(scope.Open(t), registry, migration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, foundation.Worker) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error("the application did not stop cleanly", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the application did not stop")
		}
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	services := app.Resources()
	service, err := application.Resolve(services, WebhooksKey)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := services.JobConnection()
	if err != nil {
		t.Fatal(err)
	}
	producer, err := connection.Outbox("webhooks")
	if err != nil {
		t.Fatal(err)
	}
	queue, err := invoiceDeliveryQueue(service, producer)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := services.Database()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]outbound.DeliveryState{"/up": outbound.Succeeded, "/down": outbound.Failed} {
		endpoint, _, err := subscribeInvoices(t.Context(), service, receiver.URL+path)
		if err != nil {
			t.Fatal(err)
		}
		var id outbound.DeliveryID
		if err := pool.Transaction(t.Context(), func(tx *database.Tx) error {
			id, err = sendInvoice(t.Context(), tx, queue, endpoint, InvoicePaidPayload{Invoice: "inv_1"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// The publisher's part. The deadline ends the job before its first retry.
		if _, err := deliverWebhooks.Definition().Dispatch(t.Context(), connection.Dispatcher(), outbound.DeliveryRequest{Delivery: id}, jobs.Options[outbound.DeliveryRequest]{RetryUntil: time.Now().Add(3 * time.Second)}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			rows, err := service.Deliveries(t.Context(), outbound.DeliveryQuery{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			var state outbound.DeliveryState
			for _, row := range rows {
				if row.ID == id {
					state = row.State
				}
			}
			if state == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(path, "delivery is", state, "want", want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
