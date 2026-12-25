package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/outboxtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/tracing"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Deliberate fault-injection adapter; real durable Redis is tested separately.
type durablePeer struct {
	*memory.Backend
	loseReply atomic.Bool
	accepted  atomic.Int32
}

func (*durablePeer) DurableAcceptance() bool { return true }
func (p *durablePeer) JobEnqueue(ctx context.Context, key jobs.Key, e jobs.Envelope) (bool, error) {
	inserted, err := p.Backend.JobEnqueue(ctx, key, e)
	if err != nil {
		return inserted, err
	}
	if inserted {
		p.accepted.Add(1)
	}
	if p.loseReply.Swap(false) {
		return false, errors.New("accepted but response lost")
	}
	return inserted, nil
}
func TestJobOutboxRollbackAndAmbiguousPublication(t *testing.T) {
	writer := outboxtest.Open(t)
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := &durablePeer{Backend: backend}
	definition := jobs.Define[payload]("outbox.work", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "publication", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("jobs", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	route, err := producer.PublicationRoute()
	if err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	clock := testkit.NewClock(time.Now().Add(time.Second).Truncate(time.Microsecond).Add(175 * time.Nanosecond))
	config.Clock = clock
	publisher, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := definition.Enqueue(t.Context(), tx, producer, payload{Labels: map[string]string{}}, jobs.Options[payload]{}); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if result, err := publisher.PublishOne(t.Context()); err != nil || result.Found {
		t.Fatal(result, err)
	}
	trace, err := tracing.New(true)
	if err != nil {
		t.Fatal(err)
	}
	traceContext, err := tracing.WithContext(t.Context(), trace)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := definition.Capture(traceContext, payload{Labels: map[string]string{"snapshot": "original"}}, jobs.Options[payload]{PropagateTrace: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error { _, err := pending.Enqueue(t.Context(), tx, producer); return err }); err != nil {
		t.Fatal(err)
	}
	peer.loseReply.Store(true)
	first, err := publisher.PublishOne(t.Context())
	if err != nil || !first.Committed || first.State != outbox.Pending || first.Failure == nil {
		t.Fatal(first, err)
	}
	// Publication deadlines round up to SQL precision, never before the full
	// delay measured from the original nanosecond clock sample.
	// The retry delay includes up to Jitter of additive spread.
	clock.Advance(config.RetryDelay + config.Jitter + time.Microsecond)
	second, err := publisher.PublishOne(t.Context())
	if err != nil || !second.Committed || second.State != outbox.Published || second.ID != first.ID || second.Attempts != 2 {
		t.Fatal(second, err)
	}
	if peer.accepted.Load() != 1 {
		t.Fatal("ambiguous publication duplicated queue identity")
	}
	found, err := definition.Inspect(t.Context(), dispatcher, pending.ID(), "")
	if err != nil || !found.IsSet() {
		t.Fatal("stable execution ID lost", err)
	}
	record, _ := found.Get()
	propagated, present := record.Envelope.Trace().Get()
	if !present || propagated.TraceParent() != trace.TraceParent() || record.Envelope.WireVersion() != jobs.CurrentEnvelopeVersion {
		t.Fatal("outbox retry lost captured trace envelope")
	}
	third, err := publisher.PublishOne(t.Context())
	if err != nil || third.Found {
		t.Fatal("published row selected again", err)
	}
}

func TestOrdinaryJobCannotUseReservedWorkflowMarker(t *testing.T) {
	definition := jobs.Define[payload]("foundry.workflow", 1, jobs.DefaultPolicy("default"))
	if _, err := definition.Declare(nil); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "foundry.workflow version 1") {
		t.Fatalf("declaration must identify the reserved workflow pair: %v", err)
	}
	if _, err := definition.Capture(t.Context(), payload{}, jobs.Options[payload]{}); !errors.Is(err, fault.Invalid) {
		t.Fatalf("capture accepted the reserved workflow pair: %v", err)
	}
	if _, err := jobs.Define[payload]("foundry.workflow", 2, jobs.DefaultPolicy("default")).Declare(nil); err != nil {
		t.Fatal("only version 1 is reserved", err)
	}
}

func TestMemoryOutboxPublicationIsRejected(t *testing.T) {
	f := newWorkerFixture(t, jobs.DefaultPolicy("default"), nil)
	producer, err := jobs.PrepareOutbox("jobs", f.dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := producer.PublicationRoute(); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}
func TestConcurrentOutboxPublishersSkipLockedRows(t *testing.T) {
	writer := outboxtest.Open(t)
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := &durablePeer{Backend: backend}
	d := jobs.Define[payload]("concurrent.work", 1, jobs.DefaultPolicy("default"))
	decl, err := d.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(decl)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "concurrent", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("jobs", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		for range 8 {
			if _, err := d.Enqueue(t.Context(), tx, producer, payload{Labels: map[string]string{}}, jobs.Options[payload]{}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	route, err := producer.PublicationRoute()
	if err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	config.Clock = testkit.NewClock(time.Now().Add(time.Second))
	p, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	var published atomic.Int32
	for range 8 {
		group.Go(func() {
			result, err := p.PublishOne(t.Context())
			if err != nil {
				t.Error(err)
				return
			}
			if result.State == outbox.Published {
				published.Add(1)
			}
		})
	}
	group.Wait()
	if published.Load() != 8 || peer.accepted.Load() != 8 {
		t.Fatal("publication concurrency lost or duplicated work", published.Load(), peer.accepted.Load())
	}
}

func TestWorkflowOutboxPublishesCommittedGroupAtomically(t *testing.T) {
	writer := outboxtest.Open(t)
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := &durablePeer{Backend: backend}
	definition := jobs.Define[payload]("outbox.workflow.step", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "publication", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("jobs", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	route, err := producer.PublicationRoute()
	if err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	config.Clock = testkit.NewClock(time.Now().Add(time.Second))
	p, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	build := func() jobs.Workflow {
		var steps []jobs.Step
		for range 3 {
			pending, err := definition.Capture(t.Context(), payload{Labels: map[string]string{}}, jobs.Options[payload]{})
			if err != nil {
				t.Fatal(err)
			}
			steps = append(steps, pending.Step())
		}
		group, err := jobs.NewChain(steps[:2]...)
		if err == nil {
			group, err = group.WithCatch(steps[2])
		}
		if err != nil {
			t.Fatal(err)
		}
		return group
	}
	rolledBack, committed := build(), build()
	rollback := errors.New("rollback")
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := rolledBack.Enqueue(t.Context(), tx, producer); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		_, err := committed.Enqueue(t.Context(), tx, producer)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	result, err := p.PublishOne(t.Context())
	if err != nil || !result.Committed || result.State != outbox.Published {
		t.Fatal("workflow row not published", result, err)
	}
	if found, err := committed.Status(t.Context(), dispatcher); err != nil || !found.IsSet() {
		t.Fatal("committed workflow not accepted", err)
	}
	catch, _ := committed.Envelope().Catch().Get()
	if found, err := dispatcher.Inspect(t.Context(), "default", catch.ID()); err != nil || !found.IsSet() {
		t.Fatal("the catch job was not accepted with its workflow", err)
	}
	if found, err := rolledBack.Status(t.Context(), dispatcher); err != nil || found.IsSet() {
		t.Fatal("rolled-back workflow was published", err)
	}
	if result, err := p.PublishOne(t.Context()); err != nil || result.Found {
		t.Fatal("rolled-back workflow row existed", err)
	}
}

func TestWorkflowOutboxEnforcesPayloadLimit(t *testing.T) {
	writer := outboxtest.Open(t)
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	peer := &durablePeer{Backend: backend}
	definition := jobs.Define[largePayload]("outbox.workflow.large", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(peer, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "publication", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("jobs", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	route, err := producer.PublicationRoute()
	if err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	publicationClock := testkit.NewClock(time.Now())
	config.Clock = publicationClock
	p, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	const members = 3
	build := func(textBytes int) jobs.Workflow {
		t.Helper()
		steps := make([]jobs.Step, members)
		for i := range steps {
			size := textBytes / members
			if i < textBytes%members {
				size++
			}
			pending, err := definition.Capture(t.Context(), largePayload{Text: strings.Repeat("x", size)}, jobs.Options[largePayload]{})
			if err != nil {
				t.Fatal(err)
			}
			steps[i] = pending.Step()
		}
		group, err := jobs.NewChain(steps...)
		if err != nil {
			t.Fatal(err)
		}
		return group
	}
	empty, err := build(0).Envelope().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	buildAtSize := func(size int) jobs.Workflow {
		t.Helper()
		group := build(size - len(empty))
		encoded, err := group.Envelope().MarshalJSON()
		if err != nil || len(encoded) != size {
			t.Fatal("unexpected workflow size", len(encoded), size, err)
		}
		return group
	}
	oversized := buildAtSize(value.JSONMaxBytes + 1)
	fits := buildAtSize(value.JSONMaxBytes - 1)
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		id, err := oversized.Enqueue(t.Context(), tx, producer)
		if !id.IsZero() || !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), fmt.Sprintf("outbox payload limit of %d bytes", value.JSONMaxBytes)) {
			t.Errorf("expected a fault naming the outbox payload limit, got %v", err)
		}
		_, err = fits.Enqueue(t.Context(), tx, producer)
		return err
	}); err != nil {
		t.Fatal("workflow within the outbox payload limit could not be committed:", err)
	}
	publicationClock.Set(time.Now().Add(time.Second))
	result, err := p.PublishOne(t.Context())
	if err != nil || !result.Committed || result.State != outbox.Published {
		t.Fatal("workflow row was not published", result, err)
	}
	found, err := fits.Status(t.Context(), dispatcher)
	if status, ok := found.Get(); err != nil || !ok || status.Total != members {
		t.Fatal("workflow members were not accepted", err)
	}
	if result, err := p.PublishOne(t.Context()); err != nil || result.Found {
		t.Fatal("oversized workflow left an outbox row", result, err)
	}
}

func TestEnqueueManyRecordsEveryJobOrNone(t *testing.T) {
	writer := outboxtest.Open(t)
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	definition := jobs.Define[payload]("outbox.many", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "many", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := jobs.PrepareOutbox("jobs", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := jobs.PrepareOutboxIn("jobs", dispatcher, writer.DB, writer.Schema)
	if err != nil {
		t.Fatal(err)
	}
	capture := func(n int) []jobs.Pending[payload] {
		pending := make([]jobs.Pending[payload], n)
		for i := range pending {
			if pending[i], err = definition.Capture(t.Context(), payload{Labels: map[string]string{"n": fmt.Sprint(i)}}, jobs.Options[payload]{}); err != nil {
				t.Fatal(err)
			}
		}
		return pending
	}
	stored := func() (count int) {
		t.Helper()
		if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
			return database.ScanOne(t.Context(), tx, `SELECT count(DISTINCT payload::text) FROM foundry_outbox`, nil, &count)
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Fail one marked row in the database, in this test's own schema, so a later
	// batch can fail after an earlier one was inserted.
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, statement := range []string{
			`CREATE FUNCTION reject_marked_job() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.payload::text LIKE '%reject-row%' THEN RAISE EXCEPTION 'marked job rejected'; END IF; RETURN NEW; END $$`,
			`CREATE TRIGGER reject_marked_job BEFORE INSERT ON foundry_outbox FOR EACH ROW EXECUTE FUNCTION reject_marked_job()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// More than one insert batch, through both kinds of producer.
	want := 0
	for _, producer := range []*jobs.Outbox{plain, scoped} {
		if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
			return jobs.EnqueueMany(t.Context(), tx, producer, capture(1001))
		}); err != nil {
			t.Fatal(err)
		}
		if want += 1001; stored() != want {
			t.Fatalf("stored %d jobs, want %d", stored(), want)
		}
		// The caller may handle the error and still commit: no job may remain.
		broken := append(capture(1), jobs.Pending[payload]{})
		if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
			if err := jobs.EnqueueMany(t.Context(), tx, producer, broken); err == nil {
				return errors.New("accepted an uncaptured job")
			}
			return nil
		}); err != nil || stored() != want {
			t.Fatal("failed call left jobs behind", stored(), err)
		}
		// Row 1001 fails in the second batch; the first batch must not survive.
		marked, err := definition.Capture(t.Context(), payload{Labels: map[string]string{"n": "reject-row"}}, jobs.Options[payload]{})
		if err != nil {
			t.Fatal(err)
		}
		rejected := append(capture(1000), marked)
		if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
			if err := jobs.EnqueueMany(t.Context(), tx, producer, rejected); err == nil {
				return errors.New("accepted a rejected row")
			}
			return nil
		}); err != nil || stored() != want {
			t.Fatal("failed later batch left jobs behind", stored(), err)
		}
	}
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if err := jobs.EnqueueMany(t.Context(), tx, nil, capture(1)); !errors.Is(err, fault.Invalid) {
			return fmt.Errorf("nil producer: %w", err)
		}
		return jobs.EnqueueMany(t.Context(), tx, plain, []jobs.Pending[payload]{})
	}); err != nil || stored() != want {
		t.Fatal(stored(), err)
	}
}

func TestOutboxEnqueueRefusesAScheduleTheQueueCannotAccept(t *testing.T) {
	writer := outboxtest.Open(t)
	local, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	definition := jobs.Define[payload]("outbox.schedule", 1, jobs.DefaultPolicy("default"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(backend jobs.Backend) *jobs.Outbox {
		t.Helper()
		dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "schedule", Environment: "test"}))
		if err != nil {
			t.Fatal(err)
		}
		producer, err := jobs.PrepareOutbox("jobs", dispatcher)
		if err != nil {
			t.Fatal(err)
		}
		return producer
	}
	producer, processLocal := prepare(&durablePeer{Backend: local}), prepare(local)
	capture := func(delay time.Duration) jobs.Pending[payload] {
		t.Helper()
		pending, err := definition.Capture(t.Context(), payload{Labels: map[string]string{}}, jobs.Options[payload]{At: time.Now().Add(delay)})
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	early, late := capture(jobs.MaxDelay-time.Hour), capture(jobs.MaxDelay+48*time.Hour)
	chain, err := jobs.NewChain(capture(0).Step(), late.Step())
	if err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := late.Enqueue(t.Context(), tx, producer); !errors.Is(err, fault.Invalid) {
			return fmt.Errorf("enqueue accepted a late schedule: %v", err)
		}
		if err := jobs.EnqueueMany(t.Context(), tx, producer, []jobs.Pending[payload]{capture(0), late}); !errors.Is(err, fault.Invalid) {
			return fmt.Errorf("enqueue many accepted a late schedule: %v", err)
		}
		if _, err := chain.Enqueue(t.Context(), tx, producer); !errors.Is(err, fault.Invalid) {
			return fmt.Errorf("workflow accepted a late member: %v", err)
		}
		if _, err := early.Enqueue(t.Context(), tx, producer); err != nil {
			return err
		}
		// A process-local queue can run on a test clock, so its times are not checked here.
		if _, err := late.Enqueue(t.Context(), tx, processLocal); err != nil {
			return err
		}
		return database.ScanOne(t.Context(), tx, `SELECT count(*) FROM foundry_outbox`, nil, &stored)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != 2 {
		t.Fatal("a refused schedule left an outbox row", stored)
	}
}
