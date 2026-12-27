package redis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jobtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
)

const (
	frozenJobsV100ScriptPath   = "testdata/jobs-v1.0.0.lua"
	frozenJobsV100ScriptSHA256 = "cdebd41fc115dc2400de2de27e5b368c2e1fbfe6062a4a7160a0edacf3e66cc6"
	compatJobName              = jobs.Name("compat.v100.work")
	compatJobVersion           = jobs.Version(1)
	compatLeaseTTL             = time.Hour
	compatDelay                = time.Hour
	compatRetention            = time.Hour
)

func loadFrozenJobsV100Script(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(frozenJobsV100ScriptPath)
	if err != nil {
		t.Fatalf("read frozen v1.0.0 script: %v", err)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != frozenJobsV100ScriptSHA256 {
		t.Fatalf("frozen v1.0.0 script digest = %s, want %s", got, frozenJobsV100ScriptSHA256)
	}
	return string(data)
}

func TestRedisJobsV100ScriptDigest(t *testing.T) {
	if loadFrozenJobsV100Script(t) == "" {
		t.Fatal("frozen v1.0.0 script is empty")
	}
}

func TestRedisJobsV100KeyLayout(t *testing.T) {
	key, err := jobs.NewKey(keyspace.Namespace{Application: "app", Environment: "prod"}, "emails")
	if err != nil {
		t.Fatal(err)
	}
	const base = "foundry:jobs:v1:app:prod:queue:cedbe818746cb0d6beb678b52fa4e4457afa73332ec395b7407ea21cbc5b5d23"
	want := []string{
		base + ":records",
		base + ":ready",
		base + ":leases",
		base + ":finished",
		base + ":metadata",
		base + ":unique",
		base + ":workflows",
		base + ":workflow_finished",
		base + ":index",
		base + ":envelopes",
		base + ":quarantine",
	}
	got := jobKeys(key)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobKeys(key) drifted from v1.0.0 layout:\ngot:  %q\nwant: %q", got, want)
	}
}

type v100CompatFixture struct {
	client  *Client
	current *JobBackend
	frozen  *JobBackend
	key     jobs.Key
	keys    []string
}

func newV100CompatFixture(t *testing.T) v100CompatFixture {
	t.Helper()
	return newV100CompatFixtureWithConfig(t, jobs.DefaultQueueConfig())
}

func newV100CompatFixtureWithConfig(t *testing.T, config jobs.QueueConfig) v100CompatFixture {
	t.Helper()
	script := loadFrozenJobsV100Script(t)
	client, current, key := jobFixtureWithConfig(t, config)
	frozen, err := NewJobBackend(client, config)
	if err != nil {
		t.Fatal(err)
	}
	frozen.script = script
	return v100CompatFixture{client: client, current: current, frozen: frozen, key: key, keys: jobKeys(key)}
}

func (f v100CompatFixture) pending(t *testing.T, attempts uint32, opts jobs.Options[jobtest.Payload]) jobs.Pending[jobtest.Payload] {
	t.Helper()
	policy := jobs.DefaultPolicy(f.key.Queue())
	policy.Attempts = attempts
	def := jobs.Define[jobtest.Payload](compatJobName, compatJobVersion, policy)
	p, err := def.Capture(t.Context(), jobtest.Payload{Exact: 1<<62 + 7, Text: "v1.0.0-compat"}, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f v100CompatFixture) enqueue(t *testing.T, b *JobBackend, attempts uint32, opts jobs.Options[jobtest.Payload]) jobs.Envelope {
	t.Helper()
	env := f.pending(t, attempts, opts).Envelope()
	inserted, err := b.JobEnqueue(t.Context(), f.key, env)
	if err != nil || !inserted {
		t.Fatalf("enqueue failed: inserted=%t err=%v", inserted, err)
	}
	return env
}

func (f v100CompatFixture) reserve(t *testing.T, b *JobBackend, ttl time.Duration) jobs.Reservation {
	t.Helper()
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := b.JobReserve(t.Context(), f.key, owner, ttl)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := found.Get()
	if !ok {
		t.Fatal("expected reservation, got none")
	}
	return res
}

func (f v100CompatFixture) reserveNone(t *testing.T, b *JobBackend) {
	t.Helper()
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := b.JobReserve(t.Context(), f.key, owner, compatLeaseTTL)
	if err != nil {
		t.Fatalf("idle reserve failed: %v", err)
	}
	if res, ok := found.Get(); ok {
		t.Fatalf("expected no reservation, got %s", res.Envelope.ID())
	}
}

func (f v100CompatFixture) start(t *testing.T, b *JobBackend, proof jobs.Ownership, wantAttempt uint32) {
	t.Helper()
	attempt, err := b.JobStart(t.Context(), f.key, proof)
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	if attempt != wantAttempt {
		t.Fatalf("start returned attempt %d, want %d", attempt, wantAttempt)
	}
}

func (f v100CompatFixture) finish(t *testing.T, b *JobBackend, proof jobs.Ownership, result jobs.Result, wantState jobs.State, wantReason jobs.Reason) {
	t.Helper()
	state, reason, err := b.JobFinish(t.Context(), f.key, proof, result)
	if err != nil {
		t.Fatalf("finish failed: %v", err)
	}
	if state != wantState || reason != wantReason {
		t.Fatalf("finish returned (%q, %q), want (%q, %q)", state, reason, wantState, wantReason)
	}
}

func (f v100CompatFixture) advance(t *testing.T, d time.Duration) {
	t.Helper()
	now, err := driverOf(f.client).HGet(t.Context(), f.keys[4], "time").Int64()
	if err != nil {
		t.Fatal(err)
	}
	if err := driverOf(f.client).HSet(t.Context(), f.keys[4], "time", now+d.Milliseconds()).Err(); err != nil {
		t.Fatal(err)
	}
}

func (f v100CompatFixture) stats(t *testing.T, b *JobBackend) jobs.QueueStats {
	t.Helper()
	stats, err := b.JobStats(t.Context(), f.key)
	if err != nil {
		t.Fatalf("stats failed: %v", err)
	}
	if stats.Quarantined != 0 {
		t.Fatalf("unexpected quarantined count: %d", stats.Quarantined)
	}
	return stats
}

func (f v100CompatFixture) assertNoQuarantine(t *testing.T, b *JobBackend) {
	t.Helper()
	page, err := b.JobQuarantined(t.Context(), f.key, jobs.QuarantineOptions{Limit: jobs.MaxListLimit})
	if err != nil {
		t.Fatalf("quarantined page failed: %v", err)
	}
	if len(page.Records) != 0 || !page.Next.IsZero() {
		t.Fatalf("expected empty quarantine page, got %d records next=%s", len(page.Records), page.Next)
	}
}

func (f v100CompatFixture) inspect(t *testing.T, b *JobBackend, id jobs.ExecutionID) jobs.Record {
	t.Helper()
	found, err := b.JobInspect(t.Context(), f.key, id)
	if err != nil {
		t.Fatalf("inspect %s failed: %v", id, err)
	}
	rec, ok := found.Get()
	if !ok {
		t.Fatalf("inspect %s returned absent", id)
	}
	return rec
}

func (f v100CompatFixture) inspectAbsent(t *testing.T, b *JobBackend, id jobs.ExecutionID) {
	t.Helper()
	found, err := b.JobInspect(t.Context(), f.key, id)
	if err != nil {
		t.Fatalf("inspect %s failed: %v", id, err)
	}
	if rec, ok := found.Get(); ok {
		t.Fatalf("expected %s absent, got state %q", id, rec.State)
	}
}

func (f v100CompatFixture) assertListContains(t *testing.T, b *JobBackend, want jobs.Record) {
	t.Helper()
	filters := []jobs.ListOptions{
		{Limit: jobs.MaxListLimit},
		{Limit: jobs.MaxListLimit, State: want.State},
		{Limit: jobs.MaxListLimit, State: want.State, Name: want.Envelope.Name(), Version: want.Envelope.Version()},
	}
	for _, opts := range filters {
		page, err := b.JobList(t.Context(), f.key, opts)
		if err != nil {
			t.Fatalf("list %+v failed: %v", opts, err)
		}
		if !page.Next.IsZero() {
			t.Fatalf("list %+v returned unexpected continuation %s", opts, page.Next)
		}
		matched := false
		for _, row := range page.Records {
			if row.Envelope.ID() == want.Envelope.ID() {
				if !reflect.DeepEqual(want, row) {
					t.Fatalf("list %+v record differs from inspect:\ngot:  %+v\nwant: %+v", opts, row, want)
				}
				matched = true
			}
		}
		if !matched {
			t.Fatalf("list %+v did not contain %s", opts, want.Envelope.ID())
		}
	}
}

func (f v100CompatFixture) rawRecord(t *testing.T, id jobs.ExecutionID) string {
	t.Helper()
	text, err := driverOf(f.client).HGet(t.Context(), f.keys[0], id.String()).Result()
	if errors.Is(err, driver.Nil) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (f v100CompatFixture) decodeRawHeader(t *testing.T, id jobs.ExecutionID) (jobs.State, string) {
	t.Helper()
	raw := f.rawRecord(t, id)
	if raw == "" {
		t.Fatalf("raw record %s missing", id)
	}
	var header struct {
		State jobs.State `json:"state"`
		Owner string     `json:"owner"`
	}
	if err := json.Unmarshal([]byte(raw), &header); err != nil {
		t.Fatal(err)
	}
	return header.State, header.Owner
}

func (f v100CompatFixture) nonOwnerFields(t *testing.T, raw string) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "owner")
	return fields
}

func (f v100CompatFixture) assertRecordUnchanged(t *testing.T, id jobs.ExecutionID, fn func()) {
	t.Helper()
	before := f.rawRecord(t, id)
	fn()
	if after := f.rawRecord(t, id); after != before {
		t.Fatalf("raw record %s changed unexpectedly", id)
	}
}

func (f v100CompatFixture) unrelatedProof(t *testing.T, id jobs.ExecutionID) jobs.Ownership {
	t.Helper()
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	proof, err := jobs.NewOwnership(id, owner)
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func (f v100CompatFixture) assertNoLeaseAuthority(t *testing.T, b *JobBackend, proof jobs.Ownership) {
	t.Helper()
	status, err := b.JobRenew(t.Context(), f.key, proof, compatLeaseTTL)
	if err != nil {
		t.Fatalf("renew failed: %v", err)
	}
	if status.Owned || status.CancellationRequested {
		t.Fatalf("unexpected renew authority: %+v", status)
	}
	if _, err := b.JobStart(t.Context(), f.key, proof); !errors.Is(err, jobs.ErrOwnershipLost) {
		t.Fatalf("start error = %v, want ErrOwnershipLost", err)
	}
	f.finish(t, b, proof, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
}

func (f v100CompatFixture) retryRequest(t *testing.T, rec jobs.Record) jobs.RetryRequest {
	t.Helper()
	token, err := rec.RetryToken()
	if err != nil {
		t.Fatalf("derive retry token: %v", err)
	}
	return jobs.RetryRequest{Target: rec.Envelope.Target(), Token: token}
}

func (f v100CompatFixture) assertNotRetryable(t *testing.T, b *JobBackend, target jobs.Target) {
	t.Helper()
	req := jobs.RetryRequest{Target: target, Token: jobs.RetryToken(strings.Repeat("a", 64))}
	if _, err := b.JobRetry(t.Context(), f.key, req); !errors.Is(err, jobs.ErrNotRetryable) {
		t.Fatalf("retry error = %v, want ErrNotRetryable", err)
	}
}

func (f v100CompatFixture) assertLastTransition(t *testing.T, rec jobs.Record, state jobs.State, reason jobs.Reason) {
	t.Helper()
	if rec.State != state {
		t.Fatalf("record state = %q, want %q", rec.State, state)
	}
	if len(rec.History) == 0 {
		t.Fatal("record has empty history")
	}
	last := rec.History[len(rec.History)-1]
	if last.State != state || last.Reason != reason {
		t.Fatalf("last transition = (%q, %q), want (%q, %q)", last.State, last.Reason, state, reason)
	}
}

func (f v100CompatFixture) failAtAttemptLimit(t *testing.T, writer, reaper *JobBackend) (jobs.Reservation, jobs.Record) {
	t.Helper()
	f.enqueue(t, writer, 1, jobs.Options[jobtest.Payload]{})
	res := f.reserve(t, writer, compatLeaseTTL)
	f.start(t, writer, res.Ownership, 1)
	f.advance(t, compatLeaseTTL)
	f.stats(t, reaper)
	rec := f.inspect(t, reaper, res.Envelope.ID())
	f.assertLastTransition(t, rec, jobs.Failed, jobs.AttemptLimit)
	if rec.Attempts != 1 || !rec.LeaseExpiresAt.IsZero() {
		t.Fatalf("attempt-limit record has attempts=%d expiry=%v", rec.Attempts, rec.LeaseExpiresAt)
	}
	return res, rec
}

func (f v100CompatFixture) failAtDeliveryLimit(t *testing.T, writer, reaper *JobBackend) (jobs.Reservation, jobs.Record) {
	t.Helper()
	f.enqueue(t, writer, 1, jobs.Options[jobtest.Payload]{})
	var res jobs.Reservation
	for i := range 3 {
		res = f.reserve(t, writer, compatLeaseTTL)
		f.advance(t, compatLeaseTTL)
		if i < 2 {
			f.stats(t, writer)
		} else {
			f.stats(t, reaper)
		}
	}
	rec := f.inspect(t, reaper, res.Envelope.ID())
	f.assertLastTransition(t, rec, jobs.Failed, jobs.DeliveryLimit)
	if rec.Attempts != 0 || !rec.LeaseExpiresAt.IsZero() {
		t.Fatalf("delivery-limit record has attempts=%d expiry=%v", rec.Attempts, rec.LeaseExpiresAt)
	}
	return res, rec
}

func (f v100CompatFixture) enqueueChain(t *testing.T, b *JobBackend) (jobs.WorkflowEnvelope, jobs.Envelope, jobs.Envelope) {
	t.Helper()
	head := f.pending(t, 1, jobs.Options[jobtest.Payload]{})
	child := f.pending(t, 1, jobs.Options[jobtest.Payload]{})
	chain, err := jobs.NewChain(head.Step(), child.Step())
	if err != nil {
		t.Fatal(err)
	}
	env := chain.Envelope()
	inserted, err := b.JobWorkflow(t.Context(), f.key, env)
	if err != nil || !inserted {
		t.Fatalf("enqueue workflow failed: inserted=%t err=%v", inserted, err)
	}
	steps := env.Steps()
	return env, steps[0], steps[1]
}

func (f v100CompatFixture) assertFailedChainStatus(t *testing.T, b *JobBackend, id jobs.WorkflowID) {
	t.Helper()
	found, err := b.JobWorkflowStatus(t.Context(), f.key, id)
	if err != nil {
		t.Fatalf("workflow status failed: %v", err)
	}
	status, ok := found.Get()
	if !ok || status.Kind != jobs.ChainKind || !status.Failed || !status.Finished() || status.Cancelling ||
		status.Total != 2 || status.Processed != 2 || status.Pending != 0 ||
		status.Succeeded != 0 || status.FailedJobs != 1 || status.Cancelled != 1 {
		t.Fatalf("unexpected workflow status: ok=%t %+v", ok, status)
	}
}

func TestRedisJobsV100Compatibility(t *testing.T) {
	_ = integrationConfig(t)
	t.Run("pending", func(t *testing.T) {
		f := newV100CompatFixture(t)
		redisNow, err := driverOf(f.client).Time(t.Context()).Result()
		if err != nil {
			t.Fatal(err)
		}
		j1 := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		j2 := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		j3 := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{At: redisNow.Add(compatDelay)})

		f.assertRecordUnchanged(t, j1.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Waiting != 2 || stats.Delayed != 1 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			rec1 := f.inspect(t, f.frozen, j1.ID())
			f.assertLastTransition(t, rec1, jobs.Waiting, jobs.NoReason)
			f.assertListContains(t, f.frozen, rec1)
			rec3 := f.inspect(t, f.frozen, j3.ID())
			f.assertLastTransition(t, rec3, jobs.Waiting, jobs.NoReason)
			f.assertListContains(t, f.frozen, rec3)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, j1.ID()))
			f.assertNotRetryable(t, f.frozen, j1.Target())
			if changed, err := f.frozen.JobForget(t.Context(), f.key, j1.Target()); err != nil || changed {
				t.Fatalf("forget pending = (%t, %v), want (false, nil)", changed, err)
			}
		})

		if changed, err := f.frozen.JobCancel(t.Context(), f.key, j2.Target()); err != nil || !changed {
			t.Fatalf("cancel pending = (%t, %v), want (true, nil)", changed, err)
		}
		f.assertLastTransition(t, f.inspect(t, f.current, j2.ID()), jobs.Cancelled, jobs.CancelRequested)

		res := f.reserve(t, f.frozen, compatLeaseTTL)
		if res.Envelope.ID() != j1.ID() {
			t.Fatalf("reserved %s, want %s", res.Envelope.ID(), j1.ID())
		}
		f.start(t, f.frozen, res.Ownership, 1)
		f.finish(t, f.frozen, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		f.assertLastTransition(t, f.inspect(t, f.current, j1.ID()), jobs.Succeeded, jobs.NoReason)
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("reserved", func(t *testing.T) {
		f := newV100CompatFixture(t)
		f.enqueue(t, f.current, 2, jobs.Options[jobtest.Payload]{})
		f.enqueue(t, f.current, 2, jobs.Options[jobtest.Payload]{})
		r1 := f.reserve(t, f.current, compatLeaseTTL)
		r2 := f.reserve(t, f.current, compatLeaseTTL)

		f.assertRecordUnchanged(t, r1.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Leased != 2 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, r1.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Reserved, jobs.NoReason)
			if rec.Attempts != 0 || rec.LeaseExpiresAt.IsZero() {
				t.Fatalf("unexpected reserved record: attempts=%d expiry=%v", rec.Attempts, rec.LeaseExpiresAt)
			}
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, r1.Envelope.ID()))
			f.assertNotRetryable(t, f.frozen, r1.Envelope.Target())
			if changed, err := f.frozen.JobForget(t.Context(), f.key, r1.Envelope.Target()); err != nil || changed {
				t.Fatalf("forget reserved = (%t, %v), want (false, nil)", changed, err)
			}
		})

		// With ownership, frozen renew and start succeed on r1; finish releases r2.
		status, err := f.frozen.JobRenew(t.Context(), f.key, r1.Ownership, compatLeaseTTL)
		if err != nil || !status.Owned || status.CancellationRequested {
			t.Fatalf("renew reserved = (%+v, %v)", status, err)
		}
		f.start(t, f.frozen, r1.Ownership, 1)
		f.assertLastTransition(t, f.inspect(t, f.current, r1.Envelope.ID()), jobs.Running, jobs.NoReason)

		f.finish(t, f.frozen, r2.Ownership, jobs.Result{State: jobs.Waiting, Reason: jobs.WorkerStopped}, jobs.Waiting, jobs.WorkerStopped)
		f.assertLastTransition(t, f.inspect(t, f.current, r2.Envelope.ID()), jobs.Waiting, jobs.WorkerStopped)
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("running", func(t *testing.T) {
		f := newV100CompatFixture(t)
		f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		res := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, res.Ownership, 1)
		if status, err := f.current.JobRenew(t.Context(), f.key, res.Ownership, compatLeaseTTL); err != nil || !status.Owned || status.CancellationRequested {
			t.Fatalf("current renew running = (%+v, %v)", status, err)
		}

		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Leased != 1 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Running, jobs.NoReason)
			if rec.Attempts != 1 || rec.LeaseExpiresAt.IsZero() {
				t.Fatalf("unexpected running record: attempts=%d expiry=%v", rec.Attempts, rec.LeaseExpiresAt)
			}
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
			f.assertNotRetryable(t, f.frozen, res.Envelope.Target())
			if changed, err := f.frozen.JobForget(t.Context(), f.key, res.Envelope.Target()); err != nil || changed {
				t.Fatalf("forget running = (%t, %v), want (false, nil)", changed, err)
			}
		})

		status, err := f.frozen.JobRenew(t.Context(), f.key, res.Ownership, compatLeaseTTL)
		if err != nil || !status.Owned || status.CancellationRequested {
			t.Fatalf("renew running = (%+v, %v)", status, err)
		}
		f.start(t, f.frozen, res.Ownership, 1)
		f.finish(t, f.frozen, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		f.assertLastTransition(t, f.inspect(t, f.current, res.Envelope.ID()), jobs.Succeeded, jobs.NoReason)
		if _, owner := f.decodeRawHeader(t, res.Envelope.ID()); owner != "" {
			t.Fatalf("succeeded owner = %q, want empty", owner)
		}
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("succeeded", func(t *testing.T) {
		f := newV100CompatFixture(t)
		f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		res := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, res.Ownership, 1)
		if status, err := f.current.JobRenew(t.Context(), f.key, res.Ownership, compatLeaseTTL); err != nil || !status.Owned || status.CancellationRequested {
			t.Fatalf("current renew running = (%+v, %v)", status, err)
		}
		f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)

		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Retained != 1 || stats.Failed != 0 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Succeeded, jobs.NoReason)
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
			if changed, err := f.frozen.JobCancel(t.Context(), f.key, res.Envelope.Target()); err != nil || changed {
				t.Fatalf("cancel succeeded = (%t, %v), want (false, nil)", changed, err)
			}
			f.assertNotRetryable(t, f.frozen, res.Envelope.Target())
			if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, rec); err != nil || changed {
				t.Fatalf("forget failed on succeeded = (%t, %v), want (false, nil)", changed, err)
			}
		})

		if changed, err := f.frozen.JobForget(t.Context(), f.key, res.Envelope.Target()); err != nil || !changed {
			t.Fatalf("forget succeeded = (%t, %v), want (true, nil)", changed, err)
		}
		f.inspectAbsent(t, f.frozen, res.Envelope.ID())
		f.inspectAbsent(t, f.current, res.Envelope.ID())
		if stats := f.stats(t, f.frozen); stats.Retained != 0 {
			t.Fatalf("unexpected stats after forget: %+v", stats)
		}
		f.assertNoQuarantine(t, f.frozen)
	})

	t.Run("failed_by_handler", func(t *testing.T) {
		f := newV100CompatFixture(t)
		makeFailed := func() jobs.Reservation {
			f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
			res := f.reserve(t, f.current, compatLeaseTTL)
			f.start(t, f.current, res.Ownership, 1)
			f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed}, jobs.Failed, jobs.HandlerFailed)
			return res
		}
		r1, r2, r3 := makeFailed(), makeFailed(), makeFailed()

		f.assertRecordUnchanged(t, r1.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Failed != 3 || stats.Retained != 3 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, r1.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Failed, jobs.HandlerFailed)
			if rec.Exceptions != 1 {
				t.Fatalf("exceptions = %d, want 1", rec.Exceptions)
			}
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, r1.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, r1.Envelope.ID()))
			if changed, err := f.frozen.JobCancel(t.Context(), f.key, r1.Envelope.Target()); err != nil || changed {
				t.Fatalf("cancel failed = (%t, %v), want (false, nil)", changed, err)
			}
		})

		req := f.retryRequest(t, f.inspect(t, f.frozen, r1.Envelope.ID()))
		if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || !changed {
			t.Fatalf("retry failed = (%t, %v), want (true, nil)", changed, err)
		}
		f.assertRecordUnchanged(t, r1.Envelope.ID(), func() {
			if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || changed {
				t.Fatalf("retry replay = (%t, %v), want (false, nil)", changed, err)
			}
		})
		rerun := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, rerun.Ownership, 1)
		f.finish(t, f.current, rerun.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)

		if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, f.inspect(t, f.frozen, r2.Envelope.ID())); err != nil || !changed {
			t.Fatalf("forget failed = (%t, %v), want (true, nil)", changed, err)
		}
		if changed, err := f.frozen.JobForget(t.Context(), f.key, r3.Envelope.Target()); err != nil || !changed {
			t.Fatalf("forget = (%t, %v), want (true, nil)", changed, err)
		}
		f.inspectAbsent(t, f.current, r2.Envelope.ID())
		f.inspectAbsent(t, f.current, r3.Envelope.ID())
		if stats := f.stats(t, f.frozen); stats.Failed != 0 || stats.Retained != 1 {
			t.Fatalf("unexpected final stats: %+v", stats)
		}
		f.assertNoQuarantine(t, f.frozen)
	})

	t.Run("failed_attempt_limit_owner_kept_and_consumed", func(t *testing.T) {
		f := newV100CompatFixture(t)
		res, _ := f.failAtAttemptLimit(t, f.current, f.current)
		wantOwner := hex.EncodeToString(res.Ownership.Owner().Bytes())
		if state, owner := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Failed || owner != wantOwner {
			t.Fatalf("reaped record header = (%q, %q), want (%q, %q)", state, owner, jobs.Failed, wantOwner)
		}

		// Frozen script reads, no-op mutations, stale finish with the kept owner, and sibling work leave J1 unchanged.
		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Failed != 1 || stats.Retained != 1 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Failed, jobs.AttemptLimit)
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
			if changed, err := f.frozen.JobCancel(t.Context(), f.key, res.Envelope.Target()); err != nil || changed {
				t.Fatalf("cancel failed = (%t, %v), want (false, nil)", changed, err)
			}
			sibling := f.enqueue(t, f.frozen, 1, jobs.Options[jobtest.Payload]{})
			sRes := f.reserve(t, f.frozen, compatLeaseTTL)
			if sRes.Envelope.ID() != sibling.ID() {
				t.Fatalf("reserved %s, want sibling %s", sRes.Envelope.ID(), sibling.ID())
			}
			f.start(t, f.frozen, sRes.Ownership, 1)
			f.finish(t, f.frozen, sRes.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		})

		// Current backend consumes the one-time report and clears only owner; unrelated owner leaves it untouched.
		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			f.finish(t, f.current, f.unrelatedProof(t, res.Envelope.ID()), jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})
		beforeFields := f.nonOwnerFields(t, f.rawRecord(t, res.Envelope.ID()))
		f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Failed, jobs.AttemptLimit)
		if _, owner := f.decodeRawHeader(t, res.Envelope.ID()); owner != "" {
			t.Fatalf("owner after consume = %q, want empty", owner)
		}
		if !reflect.DeepEqual(beforeFields, f.nonOwnerFields(t, f.rawRecord(t, res.Envelope.ID()))) {
			t.Fatal("consuming finish modified fields other than owner")
		}
		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})

		// Frozen script operates on the post-consumption record cleanly.
		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Failed != 1 || stats.Retained != 2 {
				t.Fatalf("unexpected post-consume stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Failed, jobs.AttemptLimit)
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
		})
		if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, f.inspect(t, f.frozen, res.Envelope.ID())); err != nil || !changed {
			t.Fatalf("forget consumed failure = (%t, %v), want (true, nil)", changed, err)
		}
		f.inspectAbsent(t, f.current, res.Envelope.ID())

		// Frozen retry, forget, and conditional forget directly on fresh owner-kept copies (S5).
		oldRerun, _ := f.failAtAttemptLimit(t, f.current, f.current)
		newRerun, _ := f.failAtAttemptLimit(t, f.current, f.current)
		toForget, _ := f.failAtAttemptLimit(t, f.current, f.current)
		toCondForget, _ := f.failAtAttemptLimit(t, f.current, f.current)

		req1 := f.retryRequest(t, f.inspect(t, f.frozen, oldRerun.Envelope.ID()))
		if changed, err := f.frozen.JobRetry(t.Context(), f.key, req1); err != nil || !changed {
			t.Fatalf("frozen retry oldRerun = (%t, %v)", changed, err)
		}
		f.assertRecordUnchanged(t, oldRerun.Envelope.ID(), func() {
			if changed, err := f.frozen.JobRetry(t.Context(), f.key, req1); err != nil || changed {
				t.Fatalf("frozen retry replay = (%t, %v)", changed, err)
			}
			f.finish(t, f.current, oldRerun.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})
		if _, owner := f.decodeRawHeader(t, oldRerun.Envelope.ID()); owner != "" {
			t.Fatalf("owner after frozen retry = %q, want empty", owner)
		}
		claim1 := f.reserve(t, f.frozen, compatLeaseTTL)
		f.start(t, f.frozen, claim1.Ownership, 1)
		f.finish(t, f.frozen, claim1.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)

		req2 := f.retryRequest(t, f.inspect(t, f.frozen, newRerun.Envelope.ID()))
		if changed, err := f.frozen.JobRetry(t.Context(), f.key, req2); err != nil || !changed {
			t.Fatalf("frozen retry newRerun = (%t, %v)", changed, err)
		}
		f.assertRecordUnchanged(t, newRerun.Envelope.ID(), func() {
			f.finish(t, f.current, newRerun.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})
		claim2 := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, claim2.Ownership, 1)
		f.finish(t, f.current, claim2.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)

		if changed, err := f.frozen.JobForget(t.Context(), f.key, toForget.Envelope.Target()); err != nil || !changed {
			t.Fatalf("frozen forget owner-kept = (%t, %v)", changed, err)
		}
		f.finish(t, f.current, toForget.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		f.inspectAbsent(t, f.current, toForget.Envelope.ID())

		if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, f.inspect(t, f.frozen, toCondForget.Envelope.ID())); err != nil || !changed {
			t.Fatalf("frozen conditional forget owner-kept = (%t, %v)", changed, err)
		}
		f.finish(t, f.current, toCondForget.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		f.inspectAbsent(t, f.current, toCondForget.Envelope.ID())
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("failed_delivery_limit_owner_kept_and_consumed", func(t *testing.T) {
		f := newV100CompatFixture(t)
		res, _ := f.failAtDeliveryLimit(t, f.current, f.current)
		wantOwner := hex.EncodeToString(res.Ownership.Owner().Bytes())
		if state, owner := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Failed || owner != wantOwner {
			t.Fatalf("delivery-limit header = (%q, %q), want (%q, %q)", state, owner, jobs.Failed, wantOwner)
		}

		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Failed != 1 || stats.Retained != 1 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.reserveNone(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Failed, jobs.DeliveryLimit)
			f.assertListContains(t, f.frozen, rec)
			f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
			if changed, err := f.frozen.JobCancel(t.Context(), f.key, res.Envelope.Target()); err != nil || changed {
				t.Fatalf("cancel delivery-limit = (%t, %v), want (false, nil)", changed, err)
			}
			sibling := f.enqueue(t, f.frozen, 1, jobs.Options[jobtest.Payload]{})
			sRes := f.reserve(t, f.frozen, compatLeaseTTL)
			if sRes.Envelope.ID() != sibling.ID() {
				t.Fatalf("reserved %s, want sibling %s", sRes.Envelope.ID(), sibling.ID())
			}
			f.start(t, f.frozen, sRes.Ownership, 1)
			f.finish(t, f.frozen, sRes.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		})

		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			f.finish(t, f.current, f.unrelatedProof(t, res.Envelope.ID()), jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})
		beforeFields := f.nonOwnerFields(t, f.rawRecord(t, res.Envelope.ID()))
		f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Failed, jobs.DeliveryLimit)
		if _, owner := f.decodeRawHeader(t, res.Envelope.ID()); owner != "" {
			t.Fatalf("owner after consume = %q, want empty", owner)
		}
		if !reflect.DeepEqual(beforeFields, f.nonOwnerFields(t, f.rawRecord(t, res.Envelope.ID()))) {
			t.Fatal("consuming finish modified fields other than owner")
		}
		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
		})

		// Frozen reads and retries the consumed delivery-limit record cleanly.
		rec := f.inspect(t, f.frozen, res.Envelope.ID())
		f.assertLastTransition(t, rec, jobs.Failed, jobs.DeliveryLimit)
		f.assertListContains(t, f.frozen, rec)
		f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
		req := f.retryRequest(t, rec)
		if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || !changed {
			t.Fatalf("frozen retry delivery-limit = (%t, %v)", changed, err)
		}
		if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || changed {
			t.Fatalf("frozen retry replay = (%t, %v)", changed, err)
		}
		claim := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, claim.Ownership, 1)
		f.finish(t, f.current, claim.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("released_for_retry", func(t *testing.T) {
		f := newV100CompatFixture(t)
		f.enqueue(t, f.current, 3, jobs.Options[jobtest.Payload]{})
		r1 := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, r1.Ownership, 1)
		f.finish(t, f.current, r1.Ownership, jobs.Result{State: jobs.Waiting, Reason: jobs.HandlerFailed, Delay: compatDelay}, jobs.Waiting, jobs.HandlerFailed)

		f.enqueue(t, f.current, 2, jobs.Options[jobtest.Payload]{})
		r2 := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, r2.Ownership, 1)
		f.finish(t, f.current, r2.Ownership, jobs.Result{State: jobs.Waiting, Reason: jobs.WorkerStopped, Refund: true}, jobs.Waiting, jobs.WorkerStopped)

		f.assertRecordUnchanged(t, r1.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Waiting != 1 || stats.Delayed != 1 {
				t.Fatalf("unexpected stats: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			rec1 := f.inspect(t, f.frozen, r1.Envelope.ID())
			f.assertLastTransition(t, rec1, jobs.Waiting, jobs.HandlerFailed)
			if rec1.Attempts != 1 || rec1.Exceptions != 1 {
				t.Fatalf("released record attempts=%d exceptions=%d, want (1, 1)", rec1.Attempts, rec1.Exceptions)
			}
			f.assertListContains(t, f.frozen, rec1)
			rec2 := f.inspect(t, f.frozen, r2.Envelope.ID())
			f.assertLastTransition(t, rec2, jobs.Waiting, jobs.WorkerStopped)
			if rec2.Attempts != 0 || rec2.Exceptions != 0 {
				t.Fatalf("refunded record attempts=%d exceptions=%d, want (0, 0)", rec2.Attempts, rec2.Exceptions)
			}
			f.assertListContains(t, f.frozen, rec2)
			f.assertNoLeaseAuthority(t, f.frozen, r1.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, r1.Envelope.ID()))
			f.assertNotRetryable(t, f.frozen, r1.Envelope.Target())
			if changed, err := f.frozen.JobForget(t.Context(), f.key, r1.Envelope.Target()); err != nil || changed {
				t.Fatalf("forget released = (%t, %v), want (false, nil)", changed, err)
			}
		})

		// Frozen claims the immediate refunded job first, then claims the delayed job after backoff.
		claim2 := f.reserve(t, f.frozen, compatLeaseTTL)
		if claim2.Envelope.ID() != r2.Envelope.ID() || claim2.Attempts != 0 {
			t.Fatalf("claimed %s attempts=%d, want %s attempts=0", claim2.Envelope.ID(), claim2.Attempts, r2.Envelope.ID())
		}
		f.start(t, f.frozen, claim2.Ownership, 1)
		f.finish(t, f.frozen, claim2.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)

		f.reserveNone(t, f.frozen)
		f.advance(t, compatDelay)
		if stats := f.stats(t, f.frozen); stats.Waiting != 1 || stats.Delayed != 0 {
			t.Fatalf("stats after delay: %+v", stats)
		}
		claim1 := f.reserve(t, f.frozen, compatLeaseTTL)
		if claim1.Envelope.ID() != r1.Envelope.ID() || claim1.Attempts != 1 || claim1.Exceptions != 1 {
			t.Fatalf("claimed %s attempts=%d exceptions=%d, want %s (1, 1)", claim1.Envelope.ID(), claim1.Attempts, claim1.Exceptions, r1.Envelope.ID())
		}
		f.start(t, f.frozen, claim1.Ownership, 2)
		f.finish(t, f.frozen, claim1.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("cancelled", func(t *testing.T) {
		f := newV100CompatFixture(t)
		c1 := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		if changed, err := f.current.JobCancel(t.Context(), f.key, c1.Target()); err != nil || !changed {
			t.Fatalf("cancel waiting = (%t, %v), want (true, nil)", changed, err)
		}
		f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		c2 := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, c2.Ownership, 1)
		if changed, err := f.current.JobCancel(t.Context(), f.key, c2.Envelope.Target()); err != nil || !changed {
			t.Fatalf("cancel running = (%t, %v), want (true, nil)", changed, err)
		}
		f.finish(t, f.current, c2.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Cancelled, jobs.CancelRequested)

		f.assertRecordUnchanged(t, c1.ID(), func() {
			f.assertRecordUnchanged(t, c2.Envelope.ID(), func() {
				stats := f.stats(t, f.frozen)
				if stats.Retained != 2 || stats.Failed != 0 {
					t.Fatalf("unexpected stats: %+v", stats)
				}
				f.assertNoQuarantine(t, f.frozen)
				f.reserveNone(t, f.frozen)
				rec1 := f.inspect(t, f.frozen, c1.ID())
				f.assertLastTransition(t, rec1, jobs.Cancelled, jobs.CancelRequested)
				f.assertListContains(t, f.frozen, rec1)
				rec2 := f.inspect(t, f.frozen, c2.Envelope.ID())
				f.assertLastTransition(t, rec2, jobs.Cancelled, jobs.CancelRequested)
				f.assertListContains(t, f.frozen, rec2)
				f.assertNoLeaseAuthority(t, f.frozen, c2.Ownership)
				f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, c1.ID()))
				if changed, err := f.frozen.JobCancel(t.Context(), f.key, c1.Target()); err != nil || changed {
					t.Fatalf("cancel already cancelled = (%t, %v)", changed, err)
				}
				f.assertNotRetryable(t, f.frozen, c1.Target())
				if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, rec1); err != nil || changed {
					t.Fatalf("forget failed on cancelled = (%t, %v)", changed, err)
				}
			})
		})

		for _, target := range []jobs.Target{c1.Target(), c2.Envelope.Target()} {
			if changed, err := f.frozen.JobForget(t.Context(), f.key, target); err != nil || !changed {
				t.Fatalf("forget cancelled %s = (%t, %v)", target.ID, changed, err)
			}
		}
		if stats := f.stats(t, f.frozen); stats.Retained != 0 {
			t.Fatalf("stats after forget: %+v", stats)
		}
		f.assertNoQuarantine(t, f.frozen)
	})

	t.Run("workflow_failed_and_cancelled", func(t *testing.T) {
		config := jobs.DefaultQueueConfig()
		config.Retention = compatRetention
		f := newV100CompatFixtureWithConfig(t, config)
		chain, headEnv, childEnv := f.enqueueChain(t, f.current)
		headRes := f.reserve(t, f.current, compatLeaseTTL)
		if headRes.Envelope.ID() != headEnv.ID() {
			t.Fatalf("reserved %s, want head %s", headRes.Envelope.ID(), headEnv.ID())
		}
		f.start(t, f.current, headRes.Ownership, 1)
		f.advance(t, compatLeaseTTL)
		f.stats(t, f.current)

		wantOwner := hex.EncodeToString(headRes.Ownership.Owner().Bytes())
		if state, owner := f.decodeRawHeader(t, headEnv.ID()); state != jobs.Failed || owner != wantOwner {
			t.Fatalf("workflow head header = (%q, %q), want (%q, %q)", state, owner, jobs.Failed, wantOwner)
		}
		if state, owner := f.decodeRawHeader(t, childEnv.ID()); state != jobs.Cancelled || owner != "" {
			t.Fatalf("workflow child header = (%q, %q), want (%q, empty)", state, owner, jobs.Cancelled)
		}

		f.assertRecordUnchanged(t, headEnv.ID(), func() {
			f.assertRecordUnchanged(t, childEnv.ID(), func() {
				stats := f.stats(t, f.frozen)
				if stats.Failed != 1 || stats.Retained != 2 {
					t.Fatalf("unexpected stats: %+v", stats)
				}
				f.assertNoQuarantine(t, f.frozen)
				f.reserveNone(t, f.frozen)
				f.assertFailedChainStatus(t, f.frozen, chain.ID())
				headRec := f.inspect(t, f.frozen, headEnv.ID())
				f.assertLastTransition(t, headRec, jobs.Failed, jobs.AttemptLimit)
				if headRec.Workflow != chain.ID() || headRec.Position != 0 {
					t.Fatalf("head workflow/position = (%s, %d)", headRec.Workflow, headRec.Position)
				}
				f.assertListContains(t, f.frozen, headRec)

				childRec := f.inspect(t, f.frozen, childEnv.ID())
				f.assertLastTransition(t, childRec, jobs.Cancelled, jobs.DependencyFailed)
				if childRec.Workflow != chain.ID() || childRec.Position != 1 {
					t.Fatalf("child workflow/position = (%s, %d)", childRec.Workflow, childRec.Position)
				}
				f.assertListContains(t, f.frozen, childRec)

				if changed, err := f.frozen.JobCancelWorkflow(t.Context(), f.key, chain.ID()); err != nil || changed {
					t.Fatalf("cancel finished workflow = (%t, %v), want (false, nil)", changed, err)
				}
				f.assertNoLeaseAuthority(t, f.frozen, headRes.Ownership)
				f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, headEnv.ID()))
				f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, childEnv.ID()))
				f.assertNotRetryable(t, f.frozen, headEnv.Target())
				if changed, err := f.frozen.JobForgetFailed(t.Context(), f.key, headRec); err != nil || changed {
					t.Fatalf("forget failed on workflow member = (%t, %v)", changed, err)
				}
				if _, err := f.frozen.JobForget(t.Context(), f.key, headEnv.Target()); !errors.Is(err, fault.Invalid) {
					t.Fatalf("forget workflow member error = %v, want fault.Invalid", err)
				}
			})
		})

		// Current consumes head's report, then frozen still reads workflow status and reaps it at retention.
		f.finish(t, f.current, headRes.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Failed, jobs.AttemptLimit)
		f.assertFailedChainStatus(t, f.frozen, chain.ID())
		f.advance(t, config.Retention)
		if stats := f.stats(t, f.frozen); stats.Failed != 0 || stats.Retained != 0 {
			t.Fatalf("stats after workflow retention = %+v, want zero", stats)
		}
		if found, err := f.frozen.JobWorkflowStatus(t.Context(), f.key, chain.ID()); err != nil || found.IsSet() {
			t.Fatalf("workflow status after retention = (%t, %v), want absent", found.IsSet(), err)
		}
		f.inspectAbsent(t, f.current, headEnv.ID())
		f.inspectAbsent(t, f.current, childEnv.ID())
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("after_manual_retry", func(t *testing.T) {
		f := newV100CompatFixture(t)
		res, failedRec := f.failAtAttemptLimit(t, f.current, f.current)
		req := f.retryRequest(t, failedRec)
		if changed, err := f.current.JobRetry(t.Context(), f.key, req); err != nil || !changed {
			t.Fatalf("current retry = (%t, %v), want (true, nil)", changed, err)
		}

		f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
			stats := f.stats(t, f.frozen)
			if stats.Waiting != 1 || stats.Failed != 0 || stats.Retained != 0 {
				t.Fatalf("unexpected stats after manual retry: %+v", stats)
			}
			f.assertNoQuarantine(t, f.frozen)
			rec := f.inspect(t, f.frozen, res.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Waiting, jobs.ManuallyRetried)
			if rec.Retries != 1 || rec.LastRetry != req.Token || rec.Attempts != 0 {
				t.Fatalf("retried record retries=%d last_retry=%q attempts=%d", rec.Retries, rec.LastRetry, rec.Attempts)
			}
			f.assertListContains(t, f.frozen, rec)
			if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || changed {
				t.Fatalf("frozen idempotent retry replay = (%t, %v), want (false, nil)", changed, err)
			}
			f.assertNoLeaseAuthority(t, f.frozen, res.Ownership)
			f.assertNoLeaseAuthority(t, f.frozen, f.unrelatedProof(t, res.Envelope.ID()))
			if changed, err := f.frozen.JobForget(t.Context(), f.key, res.Envelope.Target()); err != nil || changed {
				t.Fatalf("forget retried = (%t, %v), want (false, nil)", changed, err)
			}
		})

		claim := f.reserve(t, f.frozen, compatLeaseTTL)
		if claim.Retries != 1 || claim.Attempts != 0 {
			t.Fatalf("reserved retried job retries=%d attempts=%d", claim.Retries, claim.Attempts)
		}
		f.start(t, f.frozen, claim.Ownership, 1)
		f.finish(t, f.frozen, claim.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		done := f.inspect(t, f.current, res.Envelope.ID())
		f.assertLastTransition(t, done, jobs.Succeeded, jobs.NoReason)
		if done.Retries != 1 || done.LastRetry != req.Token {
			t.Fatalf("completed retried record retries=%d last_retry=%q", done.Retries, done.LastRetry)
		}
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("at_retention_deadline", func(t *testing.T) {
		config := jobs.DefaultQueueConfig()
		config.Retention = compatRetention
		f := newV100CompatFixtureWithConfig(t, config)

		// Failed owner-kept record removed by frozen maintenance at its retention deadline.
		failedRes, _ := f.failAtAttemptLimit(t, f.current, f.current)
		f.advance(t, config.Retention)
		if f.rawRecord(t, failedRes.Envelope.ID()) == "" {
			t.Fatal("failed record disappeared before maintenance")
		}
		if stats := f.stats(t, f.frozen); stats.Failed != 0 || stats.Retained != 0 {
			t.Fatalf("stats after frozen retention reap: %+v", stats)
		}
		if f.rawRecord(t, failedRes.Envelope.ID()) != "" {
			t.Fatal("failed record remained after frozen retention reap")
		}
		f.inspectAbsent(t, f.frozen, failedRes.Envelope.ID())
		f.finish(t, f.current, failedRes.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)

		// Succeeded record hidden and removed by frozen inspect/maintenance at its retention deadline.
		f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
		okRes := f.reserve(t, f.current, compatLeaseTTL)
		f.start(t, f.current, okRes.Ownership, 1)
		f.finish(t, f.current, okRes.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
		f.advance(t, config.Retention)
		f.inspectAbsent(t, f.frozen, okRes.Envelope.ID())
		if f.rawRecord(t, okRes.Envelope.ID()) != "" {
			t.Fatal("succeeded record remained after frozen retention deadline")
		}
		if stats := f.stats(t, f.current); stats.Retained != 0 {
			t.Fatalf("current stats after frozen retention removal: %+v", stats)
		}
		f.assertNoQuarantine(t, f.frozen)
		f.assertNoQuarantine(t, f.current)
	})

	t.Run("v100_writes_accepted_by_current", func(t *testing.T) {
		t.Run("attempt_limit_reap", func(t *testing.T) {
			f := newV100CompatFixture(t)
			f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})
			res := f.reserve(t, f.current, compatLeaseTTL)
			f.start(t, f.current, res.Ownership, 1)
			f.assertLastTransition(t, f.inspect(t, f.frozen, res.Envelope.ID()), jobs.Running, jobs.NoReason)

			f.advance(t, compatLeaseTTL)
			f.stats(t, f.frozen)
			if state, owner := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Failed || owner != "" {
				t.Fatalf("v1.0.0 reaped header = (%q, %q), want (%q, empty)", state, owner, jobs.Failed)
			}

			f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
				if stats := f.stats(t, f.current); stats.Failed != 1 || stats.Retained != 1 {
					t.Fatalf("current stats = %+v", stats)
				}
				f.assertNoQuarantine(t, f.current)
				f.reserveNone(t, f.current)
				rec := f.inspect(t, f.current, res.Envelope.ID())
				f.assertLastTransition(t, rec, jobs.Failed, jobs.AttemptLimit)
				f.assertListContains(t, f.current, rec)
				f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
			})

			req := f.retryRequest(t, f.inspect(t, f.current, res.Envelope.ID()))
			if changed, err := f.current.JobRetry(t.Context(), f.key, req); err != nil || !changed {
				t.Fatalf("current retry after v1.0.0 reap = (%t, %v)", changed, err)
			}
			claim := f.reserve(t, f.current, compatLeaseTTL)
			f.start(t, f.current, claim.Ownership, 1)
			f.finish(t, f.current, claim.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
			f.assertNoQuarantine(t, f.current)
		})

		t.Run("delivery_limit_reap", func(t *testing.T) {
			f := newV100CompatFixture(t)
			res, _ := f.failAtDeliveryLimit(t, f.current, f.frozen)
			if state, owner := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Failed || owner != "" {
				t.Fatalf("v1.0.0 delivery-limit header = (%q, %q), want (%q, empty)", state, owner, jobs.Failed)
			}
			f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
				if stats := f.stats(t, f.current); stats.Failed != 1 || stats.Retained != 1 {
					t.Fatalf("current stats = %+v", stats)
				}
				f.assertNoQuarantine(t, f.current)
				rec := f.inspect(t, f.current, res.Envelope.ID())
				f.assertLastTransition(t, rec, jobs.Failed, jobs.DeliveryLimit)
				f.assertListContains(t, f.current, rec)
				f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
			})
			if changed, err := f.current.JobForgetFailed(t.Context(), f.key, f.inspect(t, f.current, res.Envelope.ID())); err != nil || !changed {
				t.Fatalf("current forget failed after v1.0.0 reap = (%t, %v)", changed, err)
			}
			f.assertNoQuarantine(t, f.current)
		})

		t.Run("workflow_reap", func(t *testing.T) {
			config := jobs.DefaultQueueConfig()
			config.Retention = compatRetention
			f := newV100CompatFixtureWithConfig(t, config)
			chain, headEnv, childEnv := f.enqueueChain(t, f.frozen)
			headRes := f.reserve(t, f.frozen, compatLeaseTTL)
			f.start(t, f.frozen, headRes.Ownership, 1)
			f.advance(t, compatLeaseTTL)
			f.stats(t, f.frozen)

			if state, owner := f.decodeRawHeader(t, headEnv.ID()); state != jobs.Failed || owner != "" {
				t.Fatalf("v1.0.0 workflow head header = (%q, %q), want (%q, empty)", state, owner, jobs.Failed)
			}
			f.assertRecordUnchanged(t, headEnv.ID(), func() {
				f.assertRecordUnchanged(t, childEnv.ID(), func() {
					if stats := f.stats(t, f.current); stats.Failed != 1 || stats.Retained != 2 {
						t.Fatalf("current stats = %+v", stats)
					}
					f.assertNoQuarantine(t, f.current)
					f.assertFailedChainStatus(t, f.current, chain.ID())
					f.assertLastTransition(t, f.inspect(t, f.current, headEnv.ID()), jobs.Failed, jobs.AttemptLimit)
					f.assertLastTransition(t, f.inspect(t, f.current, childEnv.ID()), jobs.Cancelled, jobs.DependencyFailed)
					if changed, err := f.current.JobCancelWorkflow(t.Context(), f.key, chain.ID()); err != nil || changed {
						t.Fatalf("current cancel finished workflow = (%t, %v)", changed, err)
					}
					f.finish(t, f.current, headRes.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
				})
			})
			f.advance(t, config.Retention)
			if stats := f.stats(t, f.current); stats.Failed != 0 || stats.Retained != 0 {
				t.Fatalf("current stats after retention = %+v", stats)
			}
			f.assertNoQuarantine(t, f.current)
		})

		t.Run("direct_current_finish_after_v100_start", func(t *testing.T) {
			f := newV100CompatFixture(t)
			f.enqueue(t, f.frozen, 1, jobs.Options[jobtest.Payload]{})
			res := f.reserve(t, f.frozen, compatLeaseTTL)
			f.start(t, f.frozen, res.Ownership, 1)
			f.advance(t, compatLeaseTTL)
			// No preceding maintenance: raw record is still running when current JobFinish arrives.
			if state, _ := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Running {
				t.Fatalf("pre-finish raw state = %q, want running", state)
			}
			f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Failed, jobs.AttemptLimit)
			if state, owner := f.decodeRawHeader(t, res.Envelope.ID()); state != jobs.Failed || owner != "" {
				t.Fatalf("post-finish header = (%q, %q), want (%q, empty)", state, owner, jobs.Failed)
			}
			f.assertRecordUnchanged(t, res.Envelope.ID(), func() {
				f.finish(t, f.current, res.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
			})
			f.assertLastTransition(t, f.inspect(t, f.frozen, res.Envelope.ID()), jobs.Failed, jobs.AttemptLimit)
			f.assertLastTransition(t, f.inspect(t, f.current, res.Envelope.ID()), jobs.Failed, jobs.AttemptLimit)
			f.assertNoQuarantine(t, f.frozen)
			f.assertNoQuarantine(t, f.current)
		})

		t.Run("requeue_then_handler_failure", func(t *testing.T) {
			f := newV100CompatFixture(t)
			f.enqueue(t, f.frozen, 2, jobs.Options[jobtest.Payload]{})
			first := f.reserve(t, f.frozen, compatLeaseTTL)
			f.start(t, f.frozen, first.Ownership, 1)
			f.advance(t, compatLeaseTTL)
			f.stats(t, f.frozen)
			if state, owner := f.decodeRawHeader(t, first.Envelope.ID()); state != jobs.Waiting || owner != "" {
				t.Fatalf("v1.0.0 requeued header = (%q, %q), want (%q, empty)", state, owner, jobs.Waiting)
			}

			second := f.reserve(t, f.current, compatLeaseTTL)
			if second.Envelope.ID() != first.Envelope.ID() || second.Attempts != 1 {
				t.Fatalf("current reserved (%s, attempts=%d), want (%s, 1)", second.Envelope.ID(), second.Attempts, first.Envelope.ID())
			}
			f.start(t, f.current, second.Ownership, 2)
			f.finish(t, f.current, second.Ownership, jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed}, jobs.Failed, jobs.HandlerFailed)
			f.assertRecordUnchanged(t, first.Envelope.ID(), func() {
				f.finish(t, f.current, first.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
				f.finish(t, f.frozen, first.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
			})
			rec := f.inspect(t, f.current, first.Envelope.ID())
			f.assertLastTransition(t, rec, jobs.Failed, jobs.HandlerFailed)
			if rec.Attempts != 2 || rec.Exceptions != 1 {
				t.Fatalf("handler failure record attempts=%d exceptions=%d, want (2, 1)", rec.Attempts, rec.Exceptions)
			}
			f.assertLastTransition(t, f.inspect(t, f.frozen, first.Envelope.ID()), jobs.Failed, jobs.HandlerFailed)
			f.assertNoQuarantine(t, f.frozen)
			f.assertNoQuarantine(t, f.current)
		})

		t.Run("manual_retry_after_expiry", func(t *testing.T) {
			f := newV100CompatFixture(t)
			first, failedRec := f.failAtAttemptLimit(t, f.frozen, f.frozen)
			req := f.retryRequest(t, failedRec)
			if changed, err := f.frozen.JobRetry(t.Context(), f.key, req); err != nil || !changed {
				t.Fatalf("v1.0.0 manual retry = (%t, %v), want (true, nil)", changed, err)
			}
			f.assertRecordUnchanged(t, first.Envelope.ID(), func() {
				f.finish(t, f.current, first.Ownership, jobs.Result{State: jobs.Succeeded}, "", jobs.NoReason)
				rec := f.inspect(t, f.current, first.Envelope.ID())
				f.assertLastTransition(t, rec, jobs.Waiting, jobs.ManuallyRetried)
				if rec.Retries != 1 || rec.LastRetry != req.Token || rec.Attempts != 0 {
					t.Fatalf("retried record retries=%d last_retry=%q attempts=%d", rec.Retries, rec.LastRetry, rec.Attempts)
				}
			})
			claim := f.reserve(t, f.current, compatLeaseTTL)
			f.start(t, f.current, claim.Ownership, 1)
			f.finish(t, f.current, claim.Ownership, jobs.Result{State: jobs.Succeeded}, jobs.Succeeded, jobs.NoReason)
			done := f.inspect(t, f.frozen, first.Envelope.ID())
			f.assertLastTransition(t, done, jobs.Succeeded, jobs.NoReason)
			if done.Retries != 1 || done.LastRetry != req.Token {
				t.Fatalf("completed retried record retries=%d last_retry=%q", done.Retries, done.LastRetry)
			}
			f.assertNoQuarantine(t, f.frozen)
			f.assertNoQuarantine(t, f.current)
		})
	})

	t.Run("negative_control_extra_field_rejected_and_quarantined", func(t *testing.T) {
		t.Run("extra_record_field", func(t *testing.T) {
			f := newV100CompatFixture(t)
			env := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})

			var row map[string]json.RawMessage
			if err := json.Unmarshal([]byte(f.rawRecord(t, env.ID())), &row); err != nil {
				t.Fatal(err)
			}
			row["future_v1_field"] = json.RawMessage(`"unexpected"`)
			mutated, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if err := driverOf(f.client).HSet(t.Context(), f.keys[0], env.ID().String(), string(mutated)).Err(); err != nil {
				t.Fatal(err)
			}

			if _, err := f.frozen.JobInspect(t.Context(), f.key, env.ID()); !errors.Is(err, fault.Invalid) {
				t.Fatalf("frozen inspect with extra record field error = %v, want fault.Invalid", err)
			}
			page, err := f.frozen.JobList(t.Context(), f.key, jobs.ListOptions{Limit: jobs.MaxListLimit})
			if err != nil {
				t.Fatalf("frozen list failed: %v", err)
			}
			if len(page.Records) != 0 {
				t.Fatalf("frozen list returned %d records for quarantined job, want 0", len(page.Records))
			}
			stats, err := f.frozen.JobStats(t.Context(), f.key)
			if err != nil {
				t.Fatalf("frozen stats failed: %v", err)
			}
			if stats.Quarantined != 1 {
				t.Fatalf("frozen stats.Quarantined = %d, want 1", stats.Quarantined)
			}
			qPage, err := f.frozen.JobQuarantined(t.Context(), f.key, jobs.QuarantineOptions{Limit: jobs.MaxListLimit})
			if err != nil {
				t.Fatalf("frozen quarantined failed: %v", err)
			}
			if len(qPage.Records) != 1 || qPage.Records[0].ID != env.ID() {
				t.Fatalf("frozen quarantined records = %+v, want [%s]", qPage.Records, env.ID())
			}
		})

		t.Run("extra_history_field", func(t *testing.T) {
			f := newV100CompatFixture(t)
			env := f.enqueue(t, f.current, 1, jobs.Options[jobtest.Payload]{})

			var row map[string]json.RawMessage
			if err := json.Unmarshal([]byte(f.rawRecord(t, env.ID())), &row); err != nil {
				t.Fatal(err)
			}
			var history []map[string]json.RawMessage
			if err := json.Unmarshal(row["history"], &history); err != nil {
				t.Fatal(err)
			}
			history[0]["future_history_field"] = json.RawMessage(`1`)
			encodedHistory, err := json.Marshal(history)
			if err != nil {
				t.Fatal(err)
			}
			row["history"] = encodedHistory
			mutated, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			if err := driverOf(f.client).HSet(t.Context(), f.keys[0], env.ID().String(), string(mutated)).Err(); err != nil {
				t.Fatal(err)
			}

			if _, err := f.frozen.JobInspect(t.Context(), f.key, env.ID()); !errors.Is(err, fault.Invalid) {
				t.Fatalf("frozen inspect with extra history field error = %v, want fault.Invalid", err)
			}
			if _, err := f.frozen.JobList(t.Context(), f.key, jobs.ListOptions{Limit: jobs.MaxListLimit}); err != nil {
				t.Fatalf("frozen list failed: %v", err)
			}
			stats, err := f.frozen.JobStats(t.Context(), f.key)
			if err != nil {
				t.Fatalf("frozen stats failed: %v", err)
			}
			if stats.Quarantined != 1 {
				t.Fatalf("frozen stats.Quarantined = %d, want 1", stats.Quarantined)
			}
			qPage, err := f.frozen.JobQuarantined(t.Context(), f.key, jobs.QuarantineOptions{Limit: jobs.MaxListLimit})
			if err != nil {
				t.Fatalf("frozen quarantined failed: %v", err)
			}
			if len(qPage.Records) != 1 || qPage.Records[0].ID != env.ID() {
				t.Fatalf("frozen quarantined records = %+v, want [%s]", qPage.Records, env.ID())
			}
		})
	})
}
