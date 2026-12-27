package redis

import (
	"encoding/json"
	"errors"
	driver "github.com/redis/go-redis/v9"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jobtest"
	"github.com/weiloon1234/Foundry-Go/internal/outboxtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestRedisScheduledInstantNeverRoundsEarly(t *testing.T) {
	t.Parallel()
	for _, workflow := range []bool{false, true} {
		name := "standalone"
		if workflow {
			name = "workflow"
		}
		t.Run(name, func(t *testing.T) {
			client, backend, key := jobFixture(t)
			at := time.Now().Truncate(time.Second).Add(time.Minute + 123456*time.Nanosecond)
			d := jobs.Define[jobtest.Payload]("scheduled.boundary", 1, jobs.DefaultPolicy(key.Queue()))
			p, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{At: at})
			if err != nil {
				t.Fatal(err)
			}
			if workflow {
				group, err := jobs.NewChain(p.Step())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := backend.JobWorkflow(t.Context(), key, group.Envelope()); err != nil {
					t.Fatal(err)
				}
			} else if _, err := backend.JobEnqueue(t.Context(), key, p.Envelope()); err != nil {
				t.Fatal(err)
			}
			owner, err := lease.NewOwner()
			if err != nil {
				t.Fatal(err)
			}
			for offset := range int64(2) {
				if err := driverOf(client).HSet(t.Context(), jobKeys(key)[4], "time", at.UnixMilli()+offset).Err(); err != nil {
					t.Fatal(err)
				}
				found, err := backend.JobReserve(t.Context(), key, owner, time.Minute)
				if err != nil || found.IsSet() != (offset == 1) {
					t.Fatal("scheduled eligibility rounded early", err)
				}
			}
		})
	}
}

func TestRedisNamesAScheduleBeyondTheMaximumDelay(t *testing.T) {
	t.Parallel()
	_, backend, key := jobFixture(t)
	definition := jobs.Define[jobtest.Payload]("scheduled.far", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := definition.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{At: time.Now().Add(jobs.MaxDelay + time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	group, err := jobs.NewChain(pending.Step())
	if err != nil {
		t.Fatal(err)
	}
	_, single := backend.JobEnqueue(t.Context(), key, pending.Envelope())
	_, workflow := backend.JobWorkflow(t.Context(), key, group.Envelope())
	for _, err := range []error{single, workflow} {
		if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "maximum delay") {
			t.Fatal("the refusal does not name the schedule", err)
		}
	}
}

func TestRedisRetiredWorkflowReusesFullCapacity(t *testing.T) {
	t.Parallel()
	client, _, key := jobFixture(t)
	config := jobs.DefaultQueueConfig()
	config.MaxEntries = 1
	backend, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	d := jobs.Define[jobtest.Payload]("one.step", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	group, err := jobs.NewChain(pending.Step())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobWorkflow(t.Context(), key, group.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := backend.JobCancelWorkflow(t.Context(), key, group.ID()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	metadata := jobKeys(key)[4]
	now, err := driverOf(client).HGet(t.Context(), metadata, "time").Int64()
	if err != nil {
		t.Fatal(err)
	}
	if err := driverOf(client).HSet(t.Context(), metadata, "time", now+config.Retention.Milliseconds()).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobWorkflow(t.Context(), key, group.Envelope()); err != nil || !ok {
		t.Fatal("retired workflow still consumes capacity", err)
	}
}

func TestRedisCorruptJobCountersDoNotMutateAnyQueueKey(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"attempts", "maximum", "available", "live"} {
		t.Run(field, func(t *testing.T) {
			client, backend, key := jobFixture(t)
			d := jobs.Define[jobtest.Payload]("corrupt.counter", 1, jobs.DefaultPolicy(key.Queue()))
			pending, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := backend.JobEnqueue(t.Context(), key, pending.Envelope()); err != nil {
				t.Fatal(err)
			}
			keys := jobKeys(key)
			if field == "live" {
				if err := driverOf(client).HSet(t.Context(), keys[4], field, "0.5").Err(); err != nil {
					t.Fatal(err)
				}
			} else {
				data, err := driverOf(client).HGet(t.Context(), keys[0], pending.Envelope().ID().String()).Bytes()
				if err != nil {
					t.Fatal(err)
				}
				var row map[string]json.RawMessage
				if err := json.Unmarshal(data, &row); err != nil {
					t.Fatal(err)
				}
				row[field] = json.RawMessage("0.5")
				data, err = json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				if err := driverOf(client).HSet(t.Context(), keys[0], pending.Envelope().ID().String(), data).Err(); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() map[string]string { return snapshotJobKeys(t, client, keys) }
			before := snapshot()
			if _, err := backend.JobCancel(t.Context(), key, pending.Envelope().Target()); !errors.Is(err, fault.Invalid) {
				t.Fatal(err)
			}
			if !maps.Equal(before, snapshot()) {
				t.Fatal("corrupt counters allowed partial queue mutation")
			}
		})
	}
}

func jobFixture(t *testing.T) (*Client, *JobBackend, jobs.Key) {
	t.Helper()
	return jobFixtureWithConfig(t, jobs.DefaultQueueConfig())
}

func jobFixtureWithConfig(t *testing.T, config jobs.QueueConfig) (*Client, *JobBackend, jobs.Key) {
	t.Helper()
	client, namespace, track := integrationAddresses(t, nil)
	key, err := jobs.NewKey(namespace, "contract")
	if err != nil {
		t.Fatal(err)
	}
	for _, physical := range jobKeys(key) {
		track(physical)
	}
	backend, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	return client, backend, key
}
func TestRedisSharedJobContract(t *testing.T) {
	t.Parallel()
	jobtest.Run(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
		config := jobs.DefaultQueueConfig()
		config.MaxRetained = maxRetained
		client, backend, key := jobFixtureWithConfig(t, config)
		return jobtest.Fixture{Backend: backend, Key: key, Advance: func(d time.Duration) {
			now, err := driverOf(client).HGet(t.Context(), jobKeys(key)[4], "time").Int64()
			if err != nil {
				t.Fatal(err)
			}
			if err := driverOf(client).HSet(t.Context(), jobKeys(key)[4], "time", now+d.Milliseconds()).Err(); err != nil {
				t.Fatal(err)
			}
		}, Expire: func(reservation jobs.Reservation) {
			keys := jobKeys(key)
			raw, err := driverOf(client).HGet(t.Context(), keys[0], reservation.Envelope.ID().String()).Result()
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &record); err != nil {
				t.Fatal(err)
			}
			record["expiry"] = json.RawMessage("1")
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := driverOf(client).HSet(t.Context(), keys[0], reservation.Envelope.ID().String(), data).Err(); err != nil {
				t.Fatal(err)
			}
			if err := driverOf(client).ZAdd(t.Context(), keys[2], driver.Z{Score: 1, Member: reservation.Envelope.ID().String()}).Err(); err != nil {
				t.Fatal(err)
			}
		}}
	})
}
func TestRedisJobPolicyConflictAndCorruptionDoNotMutate(t *testing.T) {
	t.Parallel()
	client, backend, key := jobFixture(t)
	definition := jobs.Define[jobtest.Payload]("job.policy", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := definition.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.JobEnqueue(t.Context(), key, pending.Envelope()); err != nil {
		t.Fatal(err)
	}
	config := jobs.DefaultQueueConfig()
	config.MaxHistory++
	conflicting, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	before := driverOf(client).Dump(t.Context(), jobKeys(key)[0]).Val()
	// A policy mismatch is a typed operator problem: neither an overload nor an
	// invalid job (the outbox must keep retrying such rows).
	if _, err := conflicting.JobEnqueue(t.Context(), key, pending.Envelope()); !errors.Is(err, jobs.ErrQueuePolicy) || errors.Is(err, fault.Overloaded) || errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	if driverOf(client).Dump(t.Context(), jobKeys(key)[0]).Val() != before {
		t.Fatal("policy conflict mutated records")
	}
	if err := driverOf(client).HSet(t.Context(), jobKeys(key)[0], pending.Envelope().ID().String(), "corrupt").Err(); err != nil {
		t.Fatal(err)
	}
	before = driverOf(client).Dump(t.Context(), jobKeys(key)[0]).Val()
	if _, err := backend.JobInspect(t.Context(), key, pending.Envelope().ID()); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	if driverOf(client).Dump(t.Context(), jobKeys(key)[0]).Val() != before {
		t.Fatal("corruption was overwritten")
	}
}

func TestRedisQueueCapacityCountsOnlyLiveWorkAndEvictsOldestTerminal(t *testing.T) {
	t.Parallel()
	client, _, key := jobFixture(t)
	config := jobs.DefaultQueueConfig()
	config.MaxEntries, config.MaxRetained = 1, 1
	backend, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	d := jobs.Define[jobtest.Payload]("capacity.work", 1, jobs.DefaultPolicy(key.Queue()))
	var finished []jobs.ExecutionID
	for range 2 {
		pending, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := backend.JobEnqueue(t.Context(), key, pending.Envelope()); err != nil || !ok {
			t.Fatal("retained terminal record blocked enqueue", ok, err)
		}
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := backend.JobReserve(t.Context(), key, owner, time.Minute)
		reservation, ok := found.Get()
		if err != nil || !ok {
			t.Fatal(err)
		}
		if _, err := backend.JobStart(t.Context(), key, reservation.Ownership); err != nil {
			t.Fatal(err)
		}
		if applied, _, err := backend.JobFinish(t.Context(), key, reservation.Ownership, jobs.Result{State: jobs.Succeeded}); err != nil || applied == "" {
			t.Fatal(applied, err)
		}
		finished = append(finished, pending.Envelope().ID())
	}
	// The next command evicts the oldest terminal record beyond MaxRetained.
	live, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobEnqueue(t.Context(), key, live.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if found, err := backend.JobInspect(t.Context(), key, finished[0]); err != nil || found.IsSet() {
		t.Fatal("oldest terminal record was not evicted", err)
	}
	if found, err := backend.JobInspect(t.Context(), key, finished[1]); err != nil || !found.IsSet() {
		t.Fatal("newest terminal record was evicted", err)
	}
	extra, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.JobEnqueue(t.Context(), key, extra.Envelope()); !errors.Is(err, jobs.ErrQueueFull) || !errors.Is(err, fault.Overloaded) {
		t.Fatal("live capacity was not enforced as overload", err)
	}
}

// jobs.QueueConfig: "MaxEntries and MaxBytes cap live (unfinished) jobs". A manual
// retry reopens a failed job as live work, so it is admitted only when it fits.
func TestRedisManualRetryRespectsLiveQueueCapacity(t *testing.T) {
	t.Parallel()
	client, _, key := jobFixture(t)
	config := jobs.DefaultQueueConfig()
	config.MaxEntries = 1
	backend, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	d := jobs.Define[jobtest.Payload]("capacity.retry", 1, jobs.DefaultPolicy(key.Queue()))
	failed, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobEnqueue(t.Context(), key, failed.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := backend.JobReserve(t.Context(), key, owner, time.Minute)
	reservation, ok := found.Get()
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := backend.JobStart(t.Context(), key, reservation.Ownership); err != nil {
		t.Fatal(err)
	}
	if applied, _, err := backend.JobFinish(t.Context(), key, reservation.Ownership, jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed}); err != nil || applied == "" {
		t.Fatal(applied, err)
	}
	inspected, err := backend.JobInspect(t.Context(), key, failed.Envelope().ID())
	record, ok := inspected.Get()
	if err != nil || !ok {
		t.Fatal(err)
	}
	token, err := record.RetryToken()
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobEnqueue(t.Context(), key, other.Envelope()); err != nil || !ok {
		t.Fatal("failed job counted as live work", ok, err)
	}
	changed, err := backend.JobRetry(t.Context(), key, jobs.RetryRequest{Target: failed.Envelope().Target(), Token: token})
	if !errors.Is(err, jobs.ErrQueueFull) || changed {
		t.Fatal("retry was admitted past live capacity", changed, err)
	}
	inspected, err = backend.JobInspect(t.Context(), key, failed.Envelope().ID())
	if record, ok = inspected.Get(); err != nil || !ok || record.State != jobs.Failed {
		t.Fatal("rejected retry changed the failed job", err)
	}
}

func TestRedisJobStorageSeparatesEnvelopeAndSkipsNoopWrites(t *testing.T) {
	t.Parallel()
	client, backend, key := jobFixture(t)
	d := jobs.Define[jobtest.Payload]("layout.work", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := d.Capture(t.Context(), jobtest.Payload{Text: "envelope"}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.JobEnqueue(t.Context(), key, pending.Envelope()); err != nil {
		t.Fatal(err)
	}
	keys := jobKeys(key)
	id := pending.Envelope().ID().String()
	var row map[string]json.RawMessage
	if err := json.Unmarshal([]byte(driverOf(client).HGet(t.Context(), keys[0], id).Val()), &row); err != nil {
		t.Fatal(err)
	}
	if _, embedded := row["envelope"]; embedded || driverOf(client).HExists(t.Context(), keys[9], id).Val() != true {
		t.Fatal("mutable record still embeds its immutable envelope")
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := backend.JobReserve(t.Context(), key, owner, time.Minute)
	reservation, ok := found.Get()
	if err != nil || !ok || reservation.Envelope.PayloadJSON() != pending.Envelope().PayloadJSON() {
		t.Fatal("reservation did not restore the envelope", err)
	}
	before := driverOf(client).Dump(t.Context(), keys[4]).Val()
	if found, err := backend.JobReserve(t.Context(), key, owner, time.Minute); err != nil || found.IsSet() {
		t.Fatal(err)
	}
	if driverOf(client).Dump(t.Context(), keys[4]).Val() != before {
		t.Fatal("empty reservation rewrote queue metadata")
	}
}

func TestRedisJobStorageQuarantinesEmbeddedEnvelope(t *testing.T) {
	t.Parallel()
	for _, separate := range []bool{false, true} {
		t.Run(strconv.FormatBool(separate), func(t *testing.T) {
			f := newQuarantineFixture(t)
			envelope := f.enqueue(t)
			raw := f.stored(t, 9, envelope.ID())
			f.edit(t, envelope.ID(), map[string]any{"envelope": raw})
			if !separate {
				if err := driverOf(f.client).HDel(t.Context(), f.keys[9], envelope.ID().String()).Err(); err != nil {
					t.Fatal(err)
				}
			}
			before := f.stored(t, 0, envelope.ID())
			f.assertUnavailable(t, envelope)
			if found, err := f.backend.JobReserve(t.Context(), f.key, f.owner, time.Minute); err != nil || found.IsSet() {
				t.Fatal("embedded envelope reserved", err)
			}
			quarantined := f.quarantine(t)
			if len(quarantined.Records) != 1 || quarantined.Records[0].ID != envelope.ID() {
				t.Fatal("embedded envelope not quarantined")
			}
			if before != f.stored(t, 0, envelope.ID()) {
				t.Fatal("quarantine rewrote raw evidence")
			}
		})
	}
}

// A finished workflow's group bytes move from live to retained accounting and
// leave it when the group is retired.
func TestRedisFinishedWorkflowBytesAreRetainedNotLive(t *testing.T) {
	t.Parallel()
	client, backend, key := jobFixture(t)
	ctx := t.Context()
	d := jobs.Define[jobtest.Payload]("group.bytes", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := d.Capture(ctx, jobtest.Payload{Text: "step"}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	group, err := jobs.NewChain(pending.Step())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobWorkflow(ctx, key, group.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := backend.JobReserve(ctx, key, owner, time.Minute)
	claim, ok := found.Get()
	if err != nil || !ok {
		t.Fatal("expected reservation", err)
	}
	if _, err := backend.JobStart(ctx, key, claim.Ownership); err != nil {
		t.Fatal(err)
	}
	if applied, _, err := backend.JobFinish(ctx, key, claim.Ownership, jobs.Result{State: jobs.Succeeded}); err != nil || applied == "" {
		t.Fatal(applied, err)
	}
	metadata := jobKeys(key)[4]
	counter := func(field string) int64 {
		t.Helper()
		n, err := driverOf(client).HGet(ctx, metadata, field).Int64()
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if counter("live") != 0 || counter("live_bytes") != 0 || counter("retained") != 1 {
		t.Fatal("finished workflow bytes stayed live", counter("live_bytes"))
	}
	record, err := driverOf(client).HGet(ctx, jobKeys(key)[0], claim.Envelope.ID().String()).Result()
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Bytes int64 `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(record), &stored); err != nil {
		t.Fatal(err)
	}
	if counter("retained_bytes") <= stored.Bytes {
		t.Fatal("group bytes were not retained", counter("retained_bytes"), stored.Bytes)
	}
	// Retiring the group releases both its record and group bytes.
	now := counter("time")
	if err := driverOf(client).HSet(ctx, metadata, "time", now+jobs.DefaultQueueConfig().Retention.Milliseconds()).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.JobWorkflow(ctx, key, group.Envelope()); err != nil || !ok {
		t.Fatal("retired workflow was not reusable", ok, err)
	}
	if counter("retained") != 0 || counter("retained_bytes") != 0 {
		t.Fatal("retired group bytes were not released", counter("retained_bytes"))
	}
}

// An enqueue wakes only workers of its own queue.
func TestRedisWakeupsArePerQueue(t *testing.T) {
	t.Parallel()
	_, backend, key := jobFixture(t)
	_, _, other := jobFixture(t)
	mine, theirs := backend.JobWakeup(key), backend.JobWakeup(other)
	d := jobs.Define[jobtest.Payload]("wake.work", 1, jobs.DefaultPolicy(key.Queue()))
	pending, err := d.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.JobEnqueue(t.Context(), key, pending.Envelope()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-mine:
	default:
		t.Fatal("enqueue did not wake its own queue")
	}
	select {
	case <-theirs:
		t.Fatal("enqueue woke another queue")
	default:
	}
}

func TestRedisWorkflowSettlesLegacyCancelledCompletion(t *testing.T) {
	t.Parallel()
	f := newQuarantineFixture(t)
	ctx := t.Context()
	group := f.workflow(t, true, 1, true)
	envelope := group.Envelope()
	completion, _ := envelope.Completion().Get()
	catch, _ := envelope.Catch().Get()
	finally, _ := envelope.Finally().Get()
	if changed, err := f.backend.JobCancel(ctx, f.key, completion.Target()); err != nil || !changed {
		t.Fatal("cancel blocked completion", changed, err)
	}

	// The previous script wrote the same cancellation and accounting with failed=false.
	stored, err := driverOf(f.client).HGet(ctx, f.keys[6], group.ID().String()).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stored, &fields); err != nil {
		t.Fatal(err)
	}
	fields["failed"] = json.RawMessage("false")
	stored, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := driverOf(f.client).HSet(ctx, f.keys[6], group.ID().String(), stored).Err(); err != nil {
		t.Fatal(err)
	}
	status := func() jobs.WorkflowStatus {
		t.Helper()
		found, err := f.backend.JobWorkflowStatus(ctx, f.key, group.ID())
		value, present := found.Get()
		if err != nil || !present {
			t.Fatal("workflow status missing", err)
		}
		return value
	}
	// Pin the pre-upgrade state: Failed stays false until the remaining step settles.
	if s := status(); s.Failed || s.Pending != 1 || s.Cancelled != 1 || s.Finished() {
		t.Fatalf("legacy fixture: %+v", s)
	}
	step := f.reserve(t)
	if step.Envelope.ID() != envelope.Steps()[0].ID() {
		t.Fatal("legacy completion released a callback before the step settled")
	}
	f.finish(t, step, jobs.Succeeded)
	if s := status(); !s.Failed || s.FailedJobs != 0 || s.Cancelled != 1 || s.Finished() {
		t.Fatalf("settled workflow: %+v", s)
	}
	expected := map[jobs.ExecutionID]bool{catch.ID(): true, finally.ID(): true}
	for range len(expected) {
		callback := f.reserve(t)
		if !expected[callback.Envelope.ID()] {
			t.Fatal("unexpected callback")
		}
		delete(expected, callback.Envelope.ID())
		f.finish(t, callback, jobs.Succeeded)
	}
	if found, err := f.backend.JobReserve(ctx, f.key, f.owner, time.Minute); err != nil || found.IsSet() {
		t.Fatal("callback released more than once", err)
	}
	if s := status(); !s.Failed || !s.Finished() {
		t.Fatalf("finished workflow: %+v", s)
	}
}

// A queue that cannot accept work keeps the committed rows: they are published
// once the queue is repaired.
func TestRedisOutboxKeepsRowsPendingWhileTheQueueRefusesThem(t *testing.T) {
	t.Parallel()
	client, namespace, track := integrationAddresses(t, nil)
	key, err := jobs.NewKey(namespace, "publication")
	if err != nil {
		t.Fatal(err)
	}
	for _, physical := range jobKeys(key) {
		track(physical)
	}
	backend, err := NewJobBackend(client, jobs.DefaultQueueConfig())
	if err != nil {
		t.Fatal(err)
	}
	definition := jobs.Define[jobtest.Payload]("publication.work", 1, jobs.DefaultPolicy(key.Queue()))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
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
	capture := func() jobs.Pending[jobtest.Payload] {
		t.Helper()
		pending, err := definition.Capture(t.Context(), jobtest.Payload{}, jobs.Options[jobtest.Payload]{})
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	single := capture()
	chain, err := jobs.NewChain(capture().Step(), capture().Step())
	if err != nil {
		t.Fatal(err)
	}
	writer := outboxtest.Open(t)
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := single.Enqueue(t.Context(), tx, producer); err != nil {
			return err
		}
		_, err := chain.Enqueue(t.Context(), tx, producer)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	config := publisher.DefaultConfig()
	source := testkit.NewClock(time.Now().Add(time.Second))
	config.Clock = source
	publication, err := publisher.New(writer, config, route)
	if err != nil {
		t.Fatal(err)
	}
	// A string where the ready index belongs is queue state the script refuses.
	ready := jobKeys(key)[1]
	if err := driverOf(client).Set(t.Context(), ready, "foreign", 0).Err(); err != nil {
		t.Fatal(err)
	}
	results, err := publication.PublishBatch(t.Context())
	if err != nil || len(results) != 2 {
		t.Fatal(len(results), err)
	}
	for _, result := range results {
		if !result.Committed || result.State != outbox.Pending || result.Failure == nil {
			t.Fatal("refused publication did not stay pending", result.State, result.Failure)
		}
	}
	if err := driverOf(client).Del(t.Context(), ready).Err(); err != nil {
		t.Fatal(err)
	}
	source.Advance(config.RetryDelay + config.Jitter + time.Second)
	results, err = publication.PublishBatch(t.Context())
	if err != nil || len(results) != 2 {
		t.Fatal(len(results), err)
	}
	for _, result := range results {
		if !result.Committed || result.State != outbox.Published {
			t.Fatal("row was not published after the repair", result.State, result.Failure)
		}
	}
}
