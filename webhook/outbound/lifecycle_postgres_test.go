package outbound_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	httpcapturemodule "github.com/weiloon1234/Foundry-Go/httpclient/capture"
	"github.com/weiloon1234/Foundry-Go/internal/httpcapture"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound"
	"github.com/weiloon1234/Foundry-Go/webhook/outbound/command"
)

// A real worker decides finality (attempts, retry deadline, exception limit)
// and reports the terminal failure to the delivery job's failure sink.
func TestPostgresOutboundRuntimeFinalizesThroughFailureSink(t *testing.T) {
	h := open(t, 2)
	endpoint, signing, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	h.receiver.trust(t, signing)
	h.receiver.script(500, 500, 500)
	id := h.send(t, endpoint, "inv_worker")
	declaration, err := h.job.Declare(h.service)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	namespace := testkit.Namespace(t)
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	sink, err := h.job.FailureSink(h.service)
	if err != nil {
		t.Fatal(err)
	}
	config := jobs.DefaultWorkerConfig(namespace, "webhooks")
	config.Concurrency, config.PollInterval = 1, time.Millisecond
	worker, err := jobs.NewWorker(backend, registry, config, jobs.WithFailureSink(sink))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := worker.Stop(ctx); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	if _, err := h.job.Definition().Dispatch(t.Context(), dispatcher, outbound.DeliveryRequest{Delivery: id}, jobs.Options[outbound.DeliveryRequest]{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		row := h.delivery(t, id)
		if row.State == outbound.Failed {
			if row.Attempts != 2 || row.LastStatus != 500 || row.LastFailure != "status_retryable" {
				t.Fatal("terminal failure lost its last attempt", row)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exhausted delivery stayed pending", row)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPostgresOutboundReplayFailedSkipsInactiveEndpoints(t *testing.T) {
	h := open(t, 1)
	active, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/a"})
	if err != nil {
		t.Fatal(err)
	}
	inactive, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/b"})
	if err != nil {
		t.Fatal(err)
	}
	h.receiver.script(410, 410)
	kept, dropped := h.send(t, active, "inv_a"), h.send(t, inactive, "inv_b")
	h.deliver(t, kept, 0)
	h.deliver(t, dropped, 0)
	if _, err := h.service.UpdateEndpoint(t.Context(), inactive, outbound.EndpointOptions{URL: h.receiver.server.URL + "/b"}, false); err != nil {
		t.Fatal(err)
	}
	count, err := h.queue.ReplayFailed(t.Context(), value.Optional[outbound.EndpointID]{}, 10)
	if err != nil || count != 1 {
		t.Fatal("one inactive endpoint blocked replay of the others", err, count)
	}
	if h.delivery(t, kept).State != outbound.Pending || h.delivery(t, dropped).State != outbound.Failed {
		t.Fatal("replay touched the wrong deliveries")
	}
	if count, err := h.queue.ReplayFailed(t.Context(), value.Set(inactive), 10); !errors.Is(err, fault.Conflict) || count != 0 {
		t.Fatal("explicit inactive endpoint replay", err, count)
	}
}

func TestPostgresOutboundPreSendFailureIsLoggedThenFinalized(t *testing.T) {
	h := open(t, 3)
	endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	id := h.send(t, endpoint, "inv_unsigned")
	// A service with a different keyring cannot open the stored secret.
	key, err := encryption.GenerateKey("other")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := encryption.NewKeyring("other", key)
	if err != nil {
		t.Fatal(err)
	}
	clientConfig := httpclient.DefaultConfig("other")
	clientConfig.Destination = httpclient.PublicDestinations()
	client, err := httpclient.New(clientConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	other, err := outbound.New(outbound.Dependencies{DB: h.db, Keys: keys, Client: client, Clock: clock.System{}}, h.service.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	if err := other.Deliver(t.Context(), id); err == nil {
		t.Fatal("delivery without an openable secret succeeded")
	}
	if row := h.delivery(t, id); row.State != outbound.Pending || row.Attempts != 1 || row.LastFailure != "signing_unavailable" {
		t.Fatal("pre-send failure was not logged", row)
	}
	if ids, _, _ := h.receiver.received(); len(ids) != 0 {
		t.Fatal("unsigned delivery was sent")
	}
	sink, err := h.job.FailureSink(h.service)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := h.job.Definition().Capture(t.Context(), outbound.DeliveryRequest{Delivery: id}, jobs.Options[outbound.DeliveryRequest]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.RecordFailure(t.Context(), jobs.FailedJob{Queue: "webhooks", Envelope: pending.Envelope(), Reason: jobs.TimedOut}); err != nil {
		t.Fatal(err)
	}
	if row := h.delivery(t, id); row.State != outbound.Failed || row.LastFailure != "signing_unavailable" {
		t.Fatal("terminal pre-send failure stayed pending", row)
	}
}

// The record of a failure before sending has its own deadline: a delivery log
// that stays locked must not hold the delivery, its slot and shutdown.
func TestPostgresOutboundPreSendFailureRecordIsBounded(t *testing.T) {
	var schema string
	h := openConfigured(t, 3, newRestrictedClient, 4, func(c *outbound.Config) { schema = c.Schema })
	endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	id := h.send(t, endpoint, "inv_locked")
	var wg sync.WaitGroup
	// Runs after the lock is released, so an unbounded record cannot leak.
	defer wg.Wait()
	err = h.write(t, func(ctx context.Context, tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE "`+schema+`"."foundry_webhook_deliveries" IN ACCESS EXCLUSIVE MODE`); err != nil {
			return err
		}
		returned := make(chan error, 1)
		wg.Go(func() {
			// The first read waits on the lock until this deadline fails it.
			bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			returned <- h.service.Deliver(bounded, id)
		})
		select {
		case err := <-returned:
			if err == nil {
				t.Error("delivery succeeded while its log was locked")
			}
		case <-time.After(30 * time.Second):
			t.Error("recording a pre-send failure had no deadline")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresOutboundLargeSuccessfulResponseIsDelivered(t *testing.T) {
	h := open(t, 3)
	endpoint, signing, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	h.receiver.trust(t, signing)
	h.receiver.mu.Lock()
	h.receiver.bodyBytes = 5 << 20 // beyond the client's default ResponseBytes
	h.receiver.mu.Unlock()
	h.receiver.script(200)
	id := h.send(t, endpoint, "inv_large")
	h.deliver(t, id, 1)
	if row := h.delivery(t, id); row.State != outbound.Succeeded || row.Attempts != 1 || row.LastStatus != 200 {
		t.Fatal("accepted delivery with a large response was retried or failed", row)
	}
	if ids, _, _ := h.receiver.received(); len(ids) != 1 {
		t.Fatal("accepted delivery was resent", len(ids))
	}
}

func TestPostgresOutboundPruneRemovesOnlyOldFinishedDeliveries(t *testing.T) {
	h := open(t, 3)
	endpoint, _, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	h.receiver.script(204, 410)
	succeeded, failed, pending := h.send(t, endpoint, "inv_ok"), h.send(t, endpoint, "inv_rejected"), h.send(t, endpoint, "inv_pending")
	h.deliver(t, succeeded, 0)
	h.deliver(t, failed, 0)
	if count, err := h.service.PruneDeliveries(t.Context(), time.Hour, 100); err != nil || count != 0 {
		t.Fatal("recent deliveries were pruned", err, count)
	}
	if err := h.write(t, func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE foundry_webhook_deliveries SET updated_at = updated_at - interval '3 hours'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prune, err := command.Parse([]string{"webhooks", "prune", "--older-than", "2h", "--limit", "1"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := prune.Run(t.Context(), h.queue, &out); err != nil || out.String() != "pruned=2\n" {
		t.Fatal("prune command", err, out.String())
	}
	rows, err := h.service.Deliveries(t.Context(), outbound.DeliveryQuery{Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].ID != pending {
		t.Fatal("prune removed a pending delivery or kept finished ones", err, len(rows))
	}
	for _, invalid := range []struct {
		age   time.Duration
		limit int
	}{{time.Minute, 10}, {time.Hour, 0}, {time.Hour, outbound.MaxPruneBatch + 1}} {
		if _, err := h.service.PruneDeliveries(t.Context(), invalid.age, invalid.limit); err == nil {
			t.Fatal("unbounded prune accepted", invalid)
		}
	}
}

// docs/guides/webhooks.md "Delivery and retries": receiver response bodies are
// never stored. A delivery through a capture-enabled client must leave no
// response body in the capture record.
func TestPostgresOutboundCapturedClientNeverRecordsReceiverResponseBody(t *testing.T) {
	recorder, err := httpcapturemodule.NewRecorder(httpcapturemodule.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	h := openWith(t, 3, func(t *testing.T, config httpclient.Config) *httpclient.Client {
		contribution := foundation.Module{Name: "test.recorder", OnRegister: func(r *foundation.Registrar) error {
			return foundation.Contribute(r, httpcapture.OutboundSinks, "recorder", func(foundation.Resolver) (*httpcapture.Outbound, error) { return recorder, nil })
		}}
		key := foundation.NewKey[*httpclient.Client]("test.webhook.client")
		app, err := foundation.NewBuilder().Register(contribution, httpclient.Module("test.webhook.client", key, config, nil, nil)).Build(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		client, err := foundation.Resolve(app.Services(), key)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close(context.Background()) })
		return client
	})
	endpoint, signing, err := h.service.CreateEndpoint(t.Context(), outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks"})
	if err != nil {
		t.Fatal(err)
	}
	h.receiver.trust(t, signing)
	const marker = "receiver-marker-7f3a"
	h.receiver.mu.Lock()
	h.receiver.ack = `{"ack":"` + marker + `"}`
	h.receiver.mu.Unlock()
	h.receiver.script(200)
	id := h.send(t, endpoint, "inv_captured")
	h.deliver(t, id, 0)
	if row := h.delivery(t, id); row.State != outbound.Succeeded || row.LastStatus != 200 {
		t.Fatal("delivery did not succeed", row)
	}
	recorder.Recorder().Seal()
	captured := 0
	for record := recorder.Recorder().Drain(); record != nil; record = recorder.Recorder().Drain() {
		exchange := record.Snapshot
		if status, _ := exchange.Status.Get(); status == 200 {
			captured++
			if exchange.Response.Skip == httpcapture.Kept && len(exchange.Response.Bytes) > 0 || strings.Contains(string(exchange.Response.Bytes), marker) {
				t.Error("capture retained the receiver's response body", string(exchange.Response.Bytes))
			}
		}
		record.Release()
	}
	if captured != 1 {
		t.Fatal("expected one captured delivery attempt", captured)
	}
}

// docs/guides/webhooks.md "Endpoint registry": endpoints are "at most
// MaxEndpoints". Concurrent registrations must not overshoot the cap.
func TestPostgresConcurrentCreateEndpointNeverExceedsMaxEndpoints(t *testing.T) {
	const limit, racers = 2, 4
	var schema string
	h := openConfigured(t, 1, newRestrictedClient, racers+1, func(c *outbound.Config) {
		schema = c.Schema
		c.MaxEndpoints = limit
	})
	options := outbound.EndpointOptions{URL: h.receiver.server.URL + "/hooks", Events: []outbound.EventType{"invoice.paid"}}
	if _, _, err := h.service.CreateEndpoint(t.Context(), options); err != nil {
		t.Fatal(err)
	}

	table := `"` + schema + `"."foundry_webhook_endpoints"`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	results := make(chan error, racers)
	err := h.db.Transaction(ctx, func(tx *database.Tx) error {
		// The first registration can count but cannot insert. The remaining
		// registrations wait for its advisory lock before counting.
		if _, err := tx.Exec(ctx, "LOCK TABLE "+table+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		for range racers {
			wg.Go(func() {
				_, _, err := h.service.CreateEndpoint(ctx, options)
				results <- err
			})
		}
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		for {
			var waiting int
			err := database.ScanOne(ctx, tx, `WITH locks AS MATERIALIZED (
    SELECT locktype, relation, pid, granted, classid, objid, objsubid
    FROM pg_catalog.pg_locks
    WHERE database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())
), table_waiters AS (
    SELECT pid FROM locks WHERE relation = pg_catalog.to_regclass($1) AND NOT granted
)
SELECT count(*) FROM (
    SELECT pid FROM table_waiters
    UNION
    SELECT waiting.pid FROM locks AS waiting
    JOIN locks AS holder USING (locktype, classid, objid, objsubid)
    JOIN table_waiters ON table_waiters.pid = holder.pid
    WHERE waiting.locktype = 'advisory' AND NOT waiting.granted AND holder.granted
) AS blocked_registrations`, []any{table}, &waiting)
			if err != nil {
				return err
			}
			if waiting == racers {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%d of %d registrations waited on the endpoint table or its registration lock: %w", waiting, racers, ctx.Err())
			case <-poll.C:
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for range racers {
		if err := <-results; err != nil && !errors.Is(err, fault.Conflict) {
			t.Errorf("endpoint registration: %v", err)
		}
	}
	all, err := h.service.Endpoints(t.Context(), outbound.EndpointID{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != limit {
		t.Errorf("registry holds %d endpoints, want %d", len(all), limit)
	}
	var deliveries []outbound.DeliveryID
	err = h.write(t, func(ctx context.Context, tx *database.Tx) error {
		var err error
		deliveries, err = outbound.Publish(ctx, tx, h.queue, invoicePaid, InvoicePaid{Invoice: "inv_cap"})
		return err
	})
	if err != nil || len(deliveries) != limit {
		t.Fatalf("publish returned %d deliveries and error %v, want %d deliveries", len(deliveries), err, limit)
	}
}
