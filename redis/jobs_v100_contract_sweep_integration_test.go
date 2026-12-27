package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/internal/jobtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

var allJobStates = [...]jobs.State{
	jobs.Blocked,
	jobs.Waiting,
	jobs.Reserved,
	jobs.Running,
	jobs.Succeeded,
	jobs.Failed,
	jobs.Cancelled,
}

const fullSweepInterval = 32

type queueStorageSnapshot struct {
	records   map[string]string
	workflows map[string]string
	envelopes map[string]string
}

// compatSweepBackend diffs raw :records, :workflows, and :envelopes after every Redis-touching call (reads included) and validates every new or changed record with validator.
// A full JobStats, all-states JobList, tracked JobWorkflowStatus, and JobQuarantined sweep also runs every 32nd call and always once at subtest cleanup.
type compatSweepBackend struct {
	t         *testing.T
	fail      func(format string, args ...any)
	client    *Client
	key       jobs.Key
	keys      []string
	primary   *JobBackend
	validator *JobBackend
	label     string
	opMu      sync.Mutex
	calls     int
	last      queueStorageSnapshot
	workflows map[jobs.WorkflowID]struct{}
}

var _ jobs.Backend = (*compatSweepBackend)(nil)
var _ jobs.WakeBackend = (*compatSweepBackend)(nil)
var _ jobs.StatsBackend = (*compatSweepBackend)(nil)
var _ jobs.WorkflowStatusBackend = (*compatSweepBackend)(nil)
var _ jobs.RetryBackend = (*compatSweepBackend)(nil)
var _ jobs.ForgetBackend = (*compatSweepBackend)(nil)
var _ jobs.FailedForgetBackend = (*compatSweepBackend)(nil)
var _ jobs.QuarantineBackend = (*compatSweepBackend)(nil)

func newCompatSweepBackend(t *testing.T, label string, client *Client, key jobs.Key, primary, validator *JobBackend) *compatSweepBackend {
	t.Helper()
	return &compatSweepBackend{
		t:         t,
		client:    client,
		key:       key,
		keys:      jobKeys(key),
		primary:   primary,
		validator: validator,
		label:     label,
		workflows: make(map[jobs.WorkflowID]struct{}),
	}
}

func (w *compatSweepBackend) failf(format string, args ...any) {
	w.t.Helper()
	if w.fail != nil {
		w.fail(format, args...)
		return
	}
	w.t.Errorf(format, args...)
}

func (w *compatSweepBackend) readStorageLocked(ctx context.Context) (queueStorageSnapshot, int64, error) {
	pipe := driverOf(w.client).Pipeline()
	recordsCmd := pipe.HGetAll(ctx, w.keys[0])
	workflowsCmd := pipe.HGetAll(ctx, w.keys[6])
	envelopesCmd := pipe.HGetAll(ctx, w.keys[9])
	quarantineCmd := pipe.ZCard(ctx, w.keys[10])
	if _, err := pipe.Exec(ctx); err != nil {
		return queueStorageSnapshot{}, 0, err
	}
	records, err := recordsCmd.Result()
	if err != nil {
		return queueStorageSnapshot{}, 0, err
	}
	workflows, err := workflowsCmd.Result()
	if err != nil {
		return queueStorageSnapshot{}, 0, err
	}
	envelopes, err := envelopesCmd.Result()
	if err != nil {
		return queueStorageSnapshot{}, 0, err
	}
	quarantined, err := quarantineCmd.Result()
	if err != nil {
		return queueStorageSnapshot{}, 0, err
	}
	return queueStorageSnapshot{records: records, workflows: workflows, envelopes: envelopes}, quarantined, nil
}

func (w *compatSweepBackend) checkQuarantinedLocked(ctx context.Context, op string) {
	w.t.Helper()
	var after jobs.ExecutionID
	for {
		page, err := w.validator.JobQuarantined(ctx, w.key, jobs.QuarantineOptions{
			Limit: jobs.MaxListLimit,
			After: after,
		})
		if err != nil {
			w.failf("%s after %s: validator JobQuarantined refused: %v", w.label, op, err)
			return
		}
		if len(page.Records) != 0 {
			w.failf("%s after %s: validator JobQuarantined reported %d quarantined record(s) (first=%s)", w.label, op, len(page.Records), page.Records[0].ID)
			return
		}
		if page.Next.IsZero() {
			return
		}
		after = page.Next
	}
}

func (w *compatSweepBackend) fullSweepLocked(ctx context.Context, op string) {
	w.t.Helper()
	stats, err := w.validator.JobStats(ctx, w.key)
	if err != nil {
		w.failf("%s full sweep after %s: validator JobStats refused: %v", w.label, op, err)
	} else if stats.Quarantined != 0 {
		w.failf("%s full sweep after %s: validator JobStats reported %d quarantined record(s)", w.label, op, stats.Quarantined)
	}

	for _, state := range allJobStates {
		var after jobs.ExecutionID
		for {
			page, err := w.validator.JobList(ctx, w.key, jobs.ListOptions{
				Limit: jobs.MaxListLimit,
				State: state,
				After: after,
			})
			if err != nil {
				w.failf("%s full sweep after %s: validator JobList(state=%q) refused: %v", w.label, op, state, err)
				break
			}
			for _, rec := range page.Records {
				if !rec.Workflow.IsZero() {
					w.workflows[rec.Workflow] = struct{}{}
				}
			}
			if page.Next.IsZero() {
				break
			}
			after = page.Next
		}
	}

	for wid := range w.workflows {
		if _, err := w.validator.JobWorkflowStatus(ctx, w.key, wid); err != nil {
			w.failf("%s full sweep after %s: validator JobWorkflowStatus(%s) refused: %v", w.label, op, wid, err)
		}
	}
	w.checkQuarantinedLocked(ctx, op)
}

func (w *compatSweepBackend) validateAfterCallLocked(op string) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	curr, quarantineCount, err := w.readStorageLocked(ctx)
	if err != nil {
		w.failf("%s after %s: read storage snapshot failed: %v", w.label, op, err)
		return
	}
	if quarantineCount != 0 {
		w.failf("%s after %s: quarantine index has %d entry(ies)", w.label, op, quarantineCount)
		w.checkQuarantinedLocked(ctx, op)
	}

	var changedJobs []string
	for id, raw := range curr.records {
		if prev, ok := w.last.records[id]; !ok || prev != raw {
			changedJobs = append(changedJobs, id)
		} else if env, hasEnv := curr.envelopes[id]; hasEnv {
			if prevEnv, ok := w.last.envelopes[id]; !ok || prevEnv != env {
				changedJobs = append(changedJobs, id)
			}
		}
	}
	slices.Sort(changedJobs)

	var changedWorkflows []string
	for widStr, raw := range curr.workflows {
		if wid, parseErr := model.ParseID[jobs.WorkflowExecution](widStr); parseErr == nil {
			w.workflows[wid] = struct{}{}
		}
		if prev, ok := w.last.workflows[widStr]; !ok || prev != raw {
			changedWorkflows = append(changedWorkflows, widStr)
		}
	}
	slices.Sort(changedWorkflows)
	w.last = curr

	for _, idStr := range changedJobs {
		id, err := model.ParseID[jobs.Execution](idStr)
		if err != nil {
			w.failf("%s after %s: invalid stored job id %q: %v", w.label, op, idStr, err)
			continue
		}
		found, err := w.validator.JobInspect(ctx, w.key, id)
		if err != nil {
			w.failf("%s after %s: validator JobInspect(%s) refused: %v", w.label, op, id, err)
			continue
		}
		if rec, ok := found.Get(); ok && !rec.Workflow.IsZero() {
			w.workflows[rec.Workflow] = struct{}{}
		}
	}

	for _, widStr := range changedWorkflows {
		wid, err := model.ParseID[jobs.WorkflowExecution](widStr)
		if err != nil {
			w.failf("%s after %s: invalid stored workflow id %q: %v", w.label, op, widStr, err)
			continue
		}
		if _, err := w.validator.JobWorkflowStatus(ctx, w.key, wid); err != nil {
			w.failf("%s after %s: validator JobWorkflowStatus(%s) refused: %v", w.label, op, wid, err)
		}
	}

	w.calls++
	if w.calls%fullSweepInterval == 0 {
		w.fullSweepLocked(ctx, op)
	} else if len(changedJobs) > 0 || len(changedWorkflows) > 0 {
		w.checkQuarantinedLocked(ctx, op)
	}
}

func (w *compatSweepBackend) cleanupFullSweep() {
	w.t.Helper()
	w.opMu.Lock()
	defer w.opMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w.fullSweepLocked(ctx, "cleanup")
}

func (w *compatSweepBackend) runChecked(ctx context.Context, op string, key jobs.Key, call func()) {
	w.t.Helper()
	if key != w.key {
		w.failf("%s %s: unexpected key %s (want %s)", w.label, op, key, w.key)
		call()
		return
	}
	w.opMu.Lock()
	defer w.opMu.Unlock()
	call()
	if ctx.Err() != nil {
		return
	}
	w.validateAfterCallLocked(op)
}

// Pure in-memory / early-return read methods (never write in Redis).

func (w *compatSweepBackend) DurableAcceptance() bool {
	return w.primary.DurableAcceptance()
}

func (w *compatSweepBackend) JobWakeup(key jobs.Key) <-chan struct{} {
	return w.primary.JobWakeup(key)
}

func (w *compatSweepBackend) JobQuarantined(ctx context.Context, key jobs.Key, options jobs.QuarantineOptions) (jobs.QuarantinePage, error) {
	return w.primary.JobQuarantined(ctx, key, options)
}

// Every Redis-touching backend method (writes and maintenance-running reads)
// runs under opMu and validates all new or changed stored records by diff.

func (w *compatSweepBackend) JobEnqueue(ctx context.Context, key jobs.Key, envelope jobs.Envelope) (bool, error) {
	var inserted bool
	var err error
	w.runChecked(ctx, "JobEnqueue", key, func() {
		inserted, err = w.primary.JobEnqueue(ctx, key, envelope)
	})
	return inserted, err
}

func (w *compatSweepBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	var found value.Optional[jobs.Reservation]
	var err error
	w.runChecked(ctx, "JobReserve", key, func() {
		found, err = w.primary.JobReserve(ctx, key, owner, ttl)
	})
	return found, err
}

func (w *compatSweepBackend) JobStart(ctx context.Context, key jobs.Key, proof jobs.Ownership) (uint32, error) {
	var attempt uint32
	var err error
	w.runChecked(ctx, "JobStart", key, func() {
		attempt, err = w.primary.JobStart(ctx, key, proof)
	})
	return attempt, err
}

func (w *compatSweepBackend) JobRenew(ctx context.Context, key jobs.Key, proof jobs.Ownership, ttl time.Duration) (jobs.LeaseStatus, error) {
	var status jobs.LeaseStatus
	var err error
	w.runChecked(ctx, "JobRenew", key, func() {
		status, err = w.primary.JobRenew(ctx, key, proof, ttl)
	})
	return status, err
}

func (w *compatSweepBackend) JobFinish(ctx context.Context, key jobs.Key, proof jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	var state jobs.State
	var reason jobs.Reason
	var err error
	w.runChecked(ctx, "JobFinish", key, func() {
		state, reason, err = w.primary.JobFinish(ctx, key, proof, result)
	})
	return state, reason, err
}

func (w *compatSweepBackend) JobCancel(ctx context.Context, key jobs.Key, target jobs.Target) (bool, error) {
	var changed bool
	var err error
	w.runChecked(ctx, "JobCancel", key, func() {
		changed, err = w.primary.JobCancel(ctx, key, target)
	})
	return changed, err
}

func (w *compatSweepBackend) JobWorkflow(ctx context.Context, key jobs.Key, workflow jobs.WorkflowEnvelope) (bool, error) {
	var inserted bool
	var err error
	w.runChecked(ctx, "JobWorkflow", key, func() {
		inserted, err = w.primary.JobWorkflow(ctx, key, workflow)
	})
	return inserted, err
}

func (w *compatSweepBackend) JobCancelWorkflow(ctx context.Context, key jobs.Key, id jobs.WorkflowID) (bool, error) {
	var changed bool
	var err error
	w.runChecked(ctx, "JobCancelWorkflow", key, func() {
		changed, err = w.primary.JobCancelWorkflow(ctx, key, id)
	})
	return changed, err
}

func (w *compatSweepBackend) JobRetry(ctx context.Context, key jobs.Key, request jobs.RetryRequest) (bool, error) {
	var changed bool
	var err error
	w.runChecked(ctx, "JobRetry", key, func() {
		changed, err = w.primary.JobRetry(ctx, key, request)
	})
	return changed, err
}

func (w *compatSweepBackend) JobForget(ctx context.Context, key jobs.Key, target jobs.Target) (bool, error) {
	var changed bool
	var err error
	w.runChecked(ctx, "JobForget", key, func() {
		changed, err = w.primary.JobForget(ctx, key, target)
	})
	return changed, err
}

func (w *compatSweepBackend) JobForgetFailed(ctx context.Context, key jobs.Key, observed jobs.Record) (bool, error) {
	var changed bool
	var err error
	w.runChecked(ctx, "JobForgetFailed", key, func() {
		changed, err = w.primary.JobForgetFailed(ctx, key, observed)
	})
	return changed, err
}

func (w *compatSweepBackend) JobInspect(ctx context.Context, key jobs.Key, id jobs.ExecutionID) (value.Optional[jobs.Record], error) {
	var found value.Optional[jobs.Record]
	var err error
	w.runChecked(ctx, "JobInspect", key, func() {
		found, err = w.primary.JobInspect(ctx, key, id)
	})
	return found, err
}

func (w *compatSweepBackend) JobList(ctx context.Context, key jobs.Key, options jobs.ListOptions) (jobs.Page, error) {
	var page jobs.Page
	var err error
	w.runChecked(ctx, "JobList", key, func() {
		page, err = w.primary.JobList(ctx, key, options)
	})
	return page, err
}

func (w *compatSweepBackend) JobStats(ctx context.Context, key jobs.Key) (jobs.QueueStats, error) {
	var stats jobs.QueueStats
	var err error
	w.runChecked(ctx, "JobStats", key, func() {
		stats, err = w.primary.JobStats(ctx, key)
	})
	return stats, err
}

func (w *compatSweepBackend) JobWorkflowStatus(ctx context.Context, key jobs.Key, id jobs.WorkflowID) (value.Optional[jobs.WorkflowStatus], error) {
	var status value.Optional[jobs.WorkflowStatus]
	var err error
	w.runChecked(ctx, "JobWorkflowStatus", key, func() {
		status, err = w.primary.JobWorkflowStatus(ctx, key, id)
	})
	return status, err
}

func compatContractFixture(t *testing.T, maxRetained int, reverse bool) jobtest.Fixture {
	t.Helper()
	config := jobs.DefaultQueueConfig()
	config.MaxRetained = maxRetained
	f := newV100CompatFixtureWithConfig(t, config)
	primary, validator, label := f.current, f.frozen, "current->v1.0.0"
	if reverse {
		primary, validator, label = f.frozen, f.current, "v1.0.0->current"
	}
	wrapped := newCompatSweepBackend(t, label, f.client, f.key, primary, validator)
	// Registered after client.Close (LIFO) and before any worker.Stop so the
	// final full sweep runs once all background workers have exited cleanly.
	t.Cleanup(func() {
		if !t.Failed() {
			wrapped.cleanupFullSweep()
		}
	})
	return jobtest.Fixture{
		Backend: wrapped,
		Key:     f.key,
		Advance: func(d time.Duration) {
			wrapped.opMu.Lock()
			defer wrapped.opMu.Unlock()
			f.advance(t, d)
		},
		Expire: func(reservation jobs.Reservation) {
			wrapped.opMu.Lock()
			defer wrapped.opMu.Unlock()
			id := reservation.Envelope.ID().String()
			raw, err := driverOf(f.client).HGet(t.Context(), f.keys[0], id).Result()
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
			if _, err := driverOf(f.client).TxPipelined(t.Context(), func(pipe driver.Pipeliner) error {
				pipe.HSet(t.Context(), f.keys[0], id, data)
				pipe.ZAdd(t.Context(), f.keys[2], driver.Z{Score: 1, Member: id})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if wrapped.last.records != nil {
				wrapped.last.records[id] = string(data)
			}
		},
	}
}

func requireWrappedFixture(t *testing.T, f jobtest.Fixture) *compatSweepBackend {
	t.Helper()
	wrapped, ok := f.Backend.(*compatSweepBackend)
	if !ok || wrapped.primary == nil || wrapped.validator == nil || wrapped.primary == wrapped.validator {
		t.Fatalf("contract fixture did not return compatSweepBackend wrapping distinct backends: %T", f.Backend)
	}
	return wrapped
}

func TestRedisJobsV100ContractSweep(t *testing.T) {
	_ = integrationConfig(t)
	t.Parallel()

	t.Run("current_to_v100", func(t *testing.T) {
		t.Parallel()
		jobtest.Run(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
			f := compatContractFixture(t, maxRetained, false)
			requireWrappedFixture(t, f)
			return f
		})
	})

	t.Run("v100_to_current", func(t *testing.T) {
		t.Parallel()
		jobtest.RunWithoutExpiredLeaseFailureReport(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
			f := compatContractFixture(t, maxRetained, true)
			requireWrappedFixture(t, f)
			return f
		})
	})

	t.Run("negative_control_sweep_detects_incompatible_write", func(t *testing.T) {
		t.Parallel()
		t.Run("renew_field_via_contract_fixture", func(t *testing.T) {
			f := compatContractFixture(t, jobs.DefaultQueueConfig().MaxRetained, false)
			wrapped := requireWrappedFixture(t, f)
			const (
				fieldsTarget = "last_retry=true}"
				fieldsInject = "last_retry=true, renewed_at=true}"
				renewTarget  = "if owned then r.expiry = now + request.ttl; dirty[r.id] = true; result.cancelled = r.cancelled end"
				renewInject  = "if owned then r.expiry = now + request.ttl; r.renewed_at = now; dirty[r.id] = true; result.cancelled = r.cancelled end"
			)
			if !strings.Contains(jobsScript, fieldsTarget) || !strings.Contains(jobsScript, renewTarget) {
				t.Fatal("failed to locate renew target in current jobs.lua for negative control")
			}
			badScript := strings.Replace(jobsScript, fieldsTarget, fieldsInject, 1)
			badScript = strings.Replace(badScript, renewTarget, renewInject, 1)
			wrapped.primary.script = badScript

			var mu sync.Mutex
			var failures []string
			wrapped.fail = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				failures = append(failures, fmt.Sprintf(format, args...))
			}

			policy := jobs.DefaultPolicy(f.Key.Queue())
			policy.Attempts = 1
			def := jobs.Define[jobtest.Payload](compatJobName, compatJobVersion, policy)
			pending, err := def.Capture(t.Context(), jobtest.Payload{Text: "renew-neg"}, jobs.Options[jobtest.Payload]{})
			if err != nil {
				t.Fatal(err)
			}
			if inserted, err := f.Backend.JobEnqueue(t.Context(), f.Key, pending.Envelope()); err != nil || !inserted {
				t.Fatalf("enqueue = (%t, %v)", inserted, err)
			}
			owner, err := lease.NewOwner()
			if err != nil {
				t.Fatal(err)
			}
			found, err := f.Backend.JobReserve(t.Context(), f.Key, owner, compatLeaseTTL)
			res, ok := found.Get()
			if err != nil || !ok {
				t.Fatalf("reserve = (%t, %v)", ok, err)
			}
			if len(failures) != 0 {
				t.Fatalf("unexpected sweep failures before incompatible write: %v", failures)
			}

			status, err := f.Backend.JobRenew(t.Context(), f.Key, res.Ownership, compatLeaseTTL)
			if err != nil || !status.Owned {
				t.Fatalf("mutated current renew did not succeed: (%+v, %v)", status, err)
			}
			joined := strings.Join(failures, "\n")
			if !strings.Contains(joined, "after JobRenew") || !strings.Contains(joined, res.Envelope.ID().String()) || !strings.Contains(joined, "JobInspect") {
				t.Fatalf("storage-diff check did not catch mutated JobRenew:\n%s", joined)
			}
			wrapped.cleanupFullSweep()
			joined = strings.Join(failures, "\n")
			if !strings.Contains(joined, "JobQuarantined") {
				t.Fatalf("full cleanup sweep did not report quarantined record:\n%s", joined)
			}
		})

		t.Run("read_triggered_reap_field_before_deletion", func(t *testing.T) {
			f := compatContractFixture(t, jobs.DefaultQueueConfig().MaxRetained, false)
			wrapped := requireWrappedFixture(t, f)
			const (
				fieldsTarget = "last_retry=true}"
				fieldsInject = "last_retry=true, reaped_tag=true}"
				cancelTarget = "if r.cancelled then transition(r, 'cancelled', 'cancel_requested')"
				cancelInject = "if r.cancelled then r.reaped_tag = 1; transition(r, 'cancelled', 'cancel_requested')"
			)
			if !strings.Contains(jobsScript, fieldsTarget) || !strings.Contains(jobsScript, cancelTarget) {
				t.Fatal("failed to locate cancel reap target in current jobs.lua for negative control")
			}
			badScript := strings.Replace(jobsScript, fieldsTarget, fieldsInject, 1)
			badScript = strings.Replace(badScript, cancelTarget, cancelInject, 1)
			wrapped.primary.script = badScript

			var mu sync.Mutex
			var failures []string
			wrapped.fail = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				failures = append(failures, fmt.Sprintf(format, args...))
			}

			policy := jobs.DefaultPolicy(f.Key.Queue())
			policy.Attempts = 1
			def := jobs.Define[jobtest.Payload](compatJobName, compatJobVersion, policy)
			pending, err := def.Capture(t.Context(), jobtest.Payload{Text: "read-reap-neg"}, jobs.Options[jobtest.Payload]{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Backend.JobEnqueue(t.Context(), f.Key, pending.Envelope()); err != nil {
				t.Fatal(err)
			}
			owner, err := lease.NewOwner()
			if err != nil {
				t.Fatal(err)
			}
			found, err := f.Backend.JobReserve(t.Context(), f.Key, owner, compatLeaseTTL)
			res, ok := found.Get()
			if err != nil || !ok {
				t.Fatalf("reserve = (%t, %v)", ok, err)
			}
			if _, err := f.Backend.JobStart(t.Context(), f.Key, res.Ownership); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Backend.JobCancel(t.Context(), f.Key, res.Envelope.Target()); err != nil {
				t.Fatal(err)
			}
			if len(failures) != 0 {
				t.Fatalf("unexpected failures before read-triggered reap: %v", failures)
			}
			f.Expire(res)
			// First JobList reaps the cancelled lease with reaped_tag=1; second JobList deletes it after retention.
			if _, err := f.Backend.JobList(t.Context(), f.Key, jobs.ListOptions{Limit: 10}); err != nil {
				t.Fatal(err)
			}
			f.Advance(8 * 24 * time.Hour)
			if _, err := f.Backend.JobList(t.Context(), f.Key, jobs.ListOptions{Limit: 10}); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(failures, "\n")
			if !strings.Contains(joined, "after JobList") || !strings.Contains(joined, res.Envelope.ID().String()) || !strings.Contains(joined, "JobInspect") {
				t.Fatalf("storage-diff check did not catch read-triggered reap before deletion:\n%s", joined)
			}
		})
	})
}
