package jobtest

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/value"
)

// recordedLogs captures the worker's structured log messages.
type recordedLogs struct {
	slog.Handler
	mu       sync.Mutex
	messages []string
	records  []slog.Record
}

func newRecordedLogs() *recordedLogs {
	return &recordedLogs{Handler: slog.NewTextHandler(io.Discard, nil)}
}

func (l *recordedLogs) Handle(_ context.Context, record slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record)
	return nil
}

func (l *recordedLogs) Enabled(context.Context, slog.Level) bool { return true }

func (l *recordedLogs) find(prefix string) (slog.Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, record := range l.records {
		if strings.HasPrefix(record.Message, prefix) {
			return record, true
		}
	}
	return slog.Record{}, false
}

type recordingSink struct {
	mu     sync.Mutex
	failed []jobs.FailedJob
	// recorded holds one signal once a failure has been recorded.
	recorded chan struct{}
}

func (s *recordingSink) RecordFailure(_ context.Context, failed jobs.FailedJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, failed)
	select {
	case s.recorded <- struct{}{}:
	default:
	}
	return nil
}

func (s *recordingSink) snapshot() []jobs.FailedJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]jobs.FailedJob(nil), s.failed...)
}

// expireBackend expires the worker's lease right after its start was confirmed
// (or, with atReserve, right after the reservation), so the worker's own finish
// meets an expired lease. last is the worker's most recent reservation.
type expireBackend struct {
	jobs.Backend
	expire    func(jobs.Reservation)
	atReserve bool
	mu        sync.Mutex
	last      jobs.Reservation
}

func (b *expireBackend) reservation() jobs.Reservation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

func (b *expireBackend) JobWakeup(key jobs.Key) <-chan struct{} {
	if wake, ok := b.Backend.(jobs.WakeBackend); ok {
		return wake.JobWakeup(key)
	}
	return nil
}

func (b *expireBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	found, err := b.Backend.JobReserve(ctx, key, owner, ttl)
	if reservation, ok := found.Get(); ok && err == nil {
		b.mu.Lock()
		b.last = reservation
		b.mu.Unlock()
		if b.atReserve {
			b.expire(reservation)
		}
	}
	return found, err
}

func (b *expireBackend) JobStart(ctx context.Context, key jobs.Key, proof jobs.Ownership) (uint32, error) {
	attempt, err := b.Backend.JobStart(ctx, key, proof)
	if err == nil && !b.atReserve {
		b.expire(b.reservation())
	}
	return attempt, err
}

// failureSinkAfterLeaseExpiry proves that a job the queue fails because a
// worker's own lease expired at a limit reaches the failure sink exactly once
// when that worker's finish arrives, and that no other finish is told so.
func failureSinkAfterLeaseExpiry(t *testing.T, makeFixture func(*testing.T) Fixture) {
	type rig struct {
		f          Fixture
		definition jobs.Definition[Payload]
		pending    jobs.Pending[Payload]
		sink       *recordingSink
		logs       *recordedLogs
	}
	newRig := func(t *testing.T, attempts uint32) rig {
		t.Helper()
		f := makeFixture(t)
		policy := jobs.DefaultPolicy(f.Key.Queue())
		policy.Attempts = attempts
		definition := jobs.Define[Payload]("contract.lease-sink", 1, policy)
		pending, err := definition.Capture(t.Context(), Payload{}, jobs.Options[Payload]{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Backend.JobEnqueue(t.Context(), f.Key, pending.Envelope()); err != nil {
			t.Fatal(err)
		}
		return rig{f: f, definition: definition, pending: pending, sink: &recordingSink{recorded: make(chan struct{}, 1)}, logs: newRecordedLogs()}
	}
	// runWith starts a worker with the rig's sink and logs over backend. The
	// returned func drains it and waits for it to exit; cleanup calls it too.
	runWith := func(t *testing.T, r rig, backend jobs.Backend, handler func(context.Context, Payload) error) func() {
		t.Helper()
		declaration, err := r.definition.Declare(handler)
		if err != nil {
			t.Fatal(err)
		}
		registry, err := jobs.NewRegistry(declaration)
		if err != nil {
			t.Fatal(err)
		}
		config := jobs.DefaultWorkerConfig(r.f.Key.Namespace(), r.f.Key.Queue())
		config.Concurrency, config.PollInterval, config.MaxPollInterval = 1, 10*time.Millisecond, 20*time.Millisecond
		config.LeaseDuration, config.HeartbeatInterval, config.OperationTimeout = 3*time.Second, time.Second, time.Second
		worker, err := jobs.NewWorker(backend, registry, config, jobs.WithFailureSink(r.sink), jobs.WithWorkerLogger(slog.New(r.logs)))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- worker.Run(context.Background()) }()
		stop := sync.OnceFunc(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := worker.Drain(ctx); err != nil {
				t.Error(err)
			}
			<-done
		})
		t.Cleanup(stop)
		return stop
	}
	// run starts a worker whose handler always fails.
	run := func(t *testing.T, r rig, backend jobs.Backend) func() {
		t.Helper()
		return runWith(t, r, backend, func(context.Context, Payload) error {
			return safeerror.NewFault(fault.Internal, "contract handler failure")
		})
	}
	inspect := func(t *testing.T, r rig) jobs.Record {
		t.Helper()
		found, err := r.f.Backend.JobInspect(t.Context(), r.f.Key, r.pending.Envelope().ID())
		if err != nil {
			t.Fatal(err)
		}
		record, ok := found.Get()
		if !ok {
			t.Fatal("record missing")
		}
		return record
	}
	// expectOne waits for the sink to record a failure, drains the worker so no
	// further record can arrive, checks that the job failed and was recorded
	// once, then returns the recorded failure.
	expectOne := func(t *testing.T, r rig, stop func(), reason jobs.Reason) jobs.FailedJob {
		t.Helper()
		select {
		case <-r.sink.recorded:
		case <-time.After(5 * time.Second):
			t.Fatal("failure sink received no record")
		}
		stop()
		if inspect(t, r).State != jobs.Failed {
			t.Fatal("job did not reach failed")
		}
		// A later delivery could record the job again: none may remain.
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		if next, err := r.f.Backend.JobReserve(t.Context(), r.f.Key, owner, time.Minute); err != nil || next.IsSet() {
			t.Fatal("failed job is still reservable", err)
		}
		got := r.sink.snapshot()
		if len(got) != 1 {
			t.Fatalf("the queue failed the job but the failure sink received %d records, want 1", len(got))
		}
		failed := got[0]
		if failed.Envelope.ID() != r.pending.Envelope().ID() || failed.Reason != reason || failed.Queue != r.f.Key.Queue() || failed.FailedAt.IsZero() {
			t.Fatal("failure sink received a wrong record", failed.Reason)
		}
		return failed
	}
	reserve := func(t *testing.T, r rig) jobs.Reservation {
		t.Helper()
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := r.f.Backend.JobReserve(t.Context(), r.f.Key, owner, time.Minute)
		claim, ok := found.Get()
		if err != nil || !ok {
			t.Fatal("job not reservable", err)
		}
		return claim
	}
	start := func(t *testing.T, r rig, claim jobs.Reservation, want uint32) {
		t.Helper()
		if attempt, err := r.f.Backend.JobStart(t.Context(), r.f.Key, claim.Ownership); err != nil || attempt != want {
			t.Fatal(attempt, err)
		}
	}
	finishEmpty := func(t *testing.T, r rig, proof jobs.Ownership, message string) {
		t.Helper()
		if applied, reason, err := r.f.Backend.JobFinish(t.Context(), r.f.Key, proof, jobs.Result{State: jobs.Waiting, Reason: jobs.HandlerFailed}); err != nil || applied != "" || reason != jobs.NoReason {
			t.Fatal(message, applied, reason, err)
		}
	}
	t.Run("lease-expired-before-worker-finish", func(t *testing.T) {
		r := newRig(t, 1)
		backend := &expireBackend{Backend: r.f.Backend, expire: r.f.Expire}
		stop := run(t, r, backend)
		failed := expectOne(t, r, stop, jobs.AttemptLimit)
		// The queue's record holds attempts 1 and no exception for the expiry;
		// the worker's own counters (its attempt, classified as an exception)
		// are what the sink receives.
		if failed.Attempts != 1 || failed.Exceptions != 1 || failed.Retries != 0 {
			t.Fatal("failure sink counters", failed.Attempts, failed.Exceptions, failed.Retries)
		}
		if record := inspect(t, r); record.Attempts != 1 || record.Exceptions != 0 {
			t.Fatal("queue counters changed", record.Attempts, record.Exceptions)
		}
		// Reporting consumed the lease: a repeated finish gets the empty state.
		finishEmpty(t, r, backend.reservation().Ownership, "repeated finish was told again")
		if len(r.sink.snapshot()) != 1 {
			t.Fatal("repeated finish recorded again")
		}
	})
	t.Run("delivery-limit-reached-at-lease-expiry", func(t *testing.T) {
		r := newRig(t, 1)
		// Two earlier reservations expired before start (abandoned 1 and 2).
		for range 2 {
			claim := reserve(t, r)
			r.f.Expire(claim)
		}
		backend := &expireBackend{Backend: r.f.Backend, expire: r.f.Expire, atReserve: true}
		stop := run(t, r, backend)
		failed := expectOne(t, r, stop, jobs.DeliveryLimit)
		if failed.Attempts != 0 {
			t.Fatal("failure sink attempts", failed.Attempts)
		}
		finishEmpty(t, r, backend.reservation().Ownership, "repeated finish was told again")
		if len(r.sink.snapshot()) != 1 {
			t.Fatal("repeated finish recorded again")
		}
	})
	t.Run("handler-succeeded-but-lease-expired-at-limit", func(t *testing.T) {
		r := newRig(t, 1)
		backend := &expireBackend{Backend: r.f.Backend, expire: r.f.Expire}
		stop := runWith(t, r, backend, func(context.Context, Payload) error { return nil })
		failed := expectOne(t, r, stop, jobs.AttemptLimit)
		if failed.Attempts != 1 || failed.Exceptions != 0 {
			t.Fatal("failure sink counters", failed.Attempts, failed.Exceptions)
		}
		log, ok := r.logs.find("job completion unconfirmed")
		if !ok || log.Level != slog.LevelError {
			t.Fatal("the queue's failure of a succeeded attempt was not logged as an error")
		}
		attrs := map[string]string{}
		log.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
		if attrs["reason"] != string(jobs.AttemptLimit) || attrs["requested_state"] != string(jobs.Succeeded) || attrs["finalized"] != "true" {
			t.Fatal("log fields", attrs)
		}
	})
	t.Run("retained-owner-grants-nothing-before-the-report", func(t *testing.T) {
		r := newRig(t, 1)
		first := reserve(t, r)
		start(t, r, first, 1)
		r.f.Expire(first)
		if record := inspect(t, r); record.State != jobs.Failed {
			t.Fatal("lease expiry did not fail the job at its limit", record.State)
		}
		if status, err := r.f.Backend.JobRenew(t.Context(), r.f.Key, first.Ownership, time.Minute); err != nil || status.Owned {
			t.Fatal("renew was granted", status, err)
		}
		if _, err := r.f.Backend.JobStart(t.Context(), r.f.Key, first.Ownership); !errors.Is(err, jobs.ErrOwnershipLost) {
			t.Fatal("start was granted", err)
		}
		if changed, err := r.f.Backend.JobCancel(t.Context(), r.f.Key, r.pending.Envelope().Target()); err != nil || changed {
			t.Fatal("cancel changed a failed job", changed, err)
		}
		if record := inspect(t, r); record.State != jobs.Failed || record.Attempts != 1 {
			t.Fatal("refused calls changed the failed record", record.State, record.Attempts)
		}
		if applied, reason, err := r.f.Backend.JobFinish(t.Context(), r.f.Key, first.Ownership, jobs.Result{State: jobs.Waiting, Reason: jobs.HandlerFailed}); err != nil || applied != jobs.Failed || reason != jobs.AttemptLimit {
			t.Fatal("the report was lost", applied, reason, err)
		}
		finishEmpty(t, r, first.Ownership, "the failed lease was told twice")
	})
	t.Run("requeued-then-failed-by-another-worker", func(t *testing.T) {
		r := newRig(t, 2)
		first := reserve(t, r)
		start(t, r, first, 1)
		// The lease expires below the limit: the job is requeued, not failed.
		r.f.Expire(first)
		stop := run(t, r, r.f.Backend)
		// The second worker fails it through the normal path, in its own words.
		expectOne(t, r, stop, jobs.HandlerFailed)
		finishEmpty(t, r, first.Ownership, "late finish of a requeued lease")
		if len(r.sink.snapshot()) != 1 {
			t.Fatal("late finish recorded again")
		}
	})
	t.Run("a-different-lease-is-not-told", func(t *testing.T) {
		r := newRig(t, 1)
		first := reserve(t, r)
		start(t, r, first, 1)
		r.f.Expire(first)
		if record := inspect(t, r); record.State != jobs.Failed {
			t.Fatal("lease expiry did not fail the job at its limit", record.State)
		}
		other, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		proof, err := jobs.NewOwnership(first.Envelope.ID(), other)
		if err != nil {
			t.Fatal(err)
		}
		finishEmpty(t, r, proof, "another lease was told")
		// The failed lease itself was not consumed by the stranger.
		if applied, reason, err := r.f.Backend.JobFinish(t.Context(), r.f.Key, first.Ownership, jobs.Result{State: jobs.Waiting, Reason: jobs.HandlerFailed}); err != nil || applied != jobs.Failed || reason != jobs.AttemptLimit {
			t.Fatal("the failed lease was not told", applied, reason, err)
		}
		finishEmpty(t, r, first.Ownership, "the failed lease was told twice")
	})
	t.Run("manual-retry-clears-the-report", func(t *testing.T) {
		r := newRig(t, 1)
		retry, ok := r.f.Backend.(jobs.RetryBackend)
		if !ok {
			t.Fatal("built-in authority lacks retries")
		}
		first := reserve(t, r)
		start(t, r, first, 1)
		r.f.Expire(first)
		token, err := inspect(t, r).RetryToken()
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := retry.JobRetry(t.Context(), r.f.Key, jobs.RetryRequest{Target: r.pending.Envelope().Target(), Token: token}); err != nil || !changed {
			t.Fatal(changed, err)
		}
		finishEmpty(t, r, first.Ownership, "late finish after an operator retry")
		if record := inspect(t, r); record.State != jobs.Waiting {
			t.Fatal("late finish changed the retried job", record.State)
		}
		if len(r.sink.snapshot()) != 0 {
			t.Fatal("late finish recorded a failure")
		}
	})
}
