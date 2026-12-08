package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/internal/jobtest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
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

// compatSweepBackend checks every mutating call with validator JobInspect (and named workflow status) and JobQuarantined.
// The full JobStats, all-states JobList, and tracked workflow sweep runs every 32nd write and always once at subtest cleanup.
type compatSweepBackend struct {
	t         *testing.T
	fail      func(format string, args ...any)
	primary   *JobBackend
	validator *JobBackend
	label     string
	mu        sync.Mutex
	writes    int
	workflows map[jobs.Key]map[jobs.WorkflowID]struct{}
}

var _ jobs.Backend = (*compatSweepBackend)(nil)
var _ jobs.WakeBackend = (*compatSweepBackend)(nil)
var _ jobs.StatsBackend = (*compatSweepBackend)(nil)
var _ jobs.WorkflowStatusBackend = (*compatSweepBackend)(nil)
var _ jobs.RetryBackend = (*compatSweepBackend)(nil)
var _ jobs.ForgetBackend = (*compatSweepBackend)(nil)
var _ jobs.FailedForgetBackend = (*compatSweepBackend)(nil)
var _ jobs.QuarantineBackend = (*compatSweepBackend)(nil)

func newCompatSweepBackend(t *testing.T, label string, primary, validator *JobBackend) *compatSweepBackend {
	t.Helper()
	return &compatSweepBackend{
		t:         t,
		primary:   primary,
		validator: validator,
		label:     label,
		workflows: make(map[jobs.Key]map[jobs.WorkflowID]struct{}),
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

func (w *compatSweepBackend) trackWorkflowLocked(key jobs.Key, id jobs.WorkflowID) {
	if id.IsZero() {
		return
	}
	set := w.workflows[key]
	if set == nil {
		set = make(map[jobs.WorkflowID]struct{})
		w.workflows[key] = set
	}
	set[id] = struct{}{}
}

func (w *compatSweepBackend) sweep(op string, key jobs.Key, jobIDs []jobs.ExecutionID, workflowIDs []jobs.WorkflowID) {
	w.t.Helper()
	w.sweepMode(op, key, jobIDs, workflowIDs, false)
}

func (w *compatSweepBackend) sweepFull(op string, key jobs.Key) {
	w.t.Helper()
	w.sweepMode(op, key, nil, nil, true)
}

func (w *compatSweepBackend) sweepMode(op string, key jobs.Key, jobIDs []jobs.ExecutionID, workflowIDs []jobs.WorkflowID, forceFull bool) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()

	full := forceFull
	if !forceFull {
		w.writes++
		full = w.writes%fullSweepInterval == 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, wid := range workflowIDs {
		w.trackWorkflowLocked(key, wid)
	}

	seenJobs := make(map[jobs.ExecutionID]struct{}, len(jobIDs))
	for _, id := range jobIDs {
		if id.IsZero() {
			continue
		}
		if _, dup := seenJobs[id]; dup {
			continue
		}
		seenJobs[id] = struct{}{}
		found, err := w.validator.JobInspect(ctx, key, id)
		if err != nil {
			w.failf("%s sweep after %s: JobInspect(%s) refused: %v", w.label, op, id, err)
			continue
		}
		if rec, ok := found.Get(); ok {
			w.trackWorkflowLocked(key, rec.Workflow)
		}
	}

	if full {
		stats, err := w.validator.JobStats(ctx, key)
		if err != nil {
			w.failf("%s sweep after %s: JobStats refused: %v", w.label, op, err)
		} else if stats.Quarantined != 0 {
			w.failf("%s sweep after %s: JobStats reported %d quarantined record(s)", w.label, op, stats.Quarantined)
		}

		for _, state := range allJobStates {
			var after jobs.ExecutionID
			for {
				page, err := w.validator.JobList(ctx, key, jobs.ListOptions{
					Limit: jobs.MaxListLimit,
					State: state,
					After: after,
				})
				if err != nil {
					w.failf("%s sweep after %s: JobList(state=%q) refused: %v", w.label, op, state, err)
					break
				}
				for _, rec := range page.Records {
					w.trackWorkflowLocked(key, rec.Workflow)
				}
				if page.Next.IsZero() {
					break
				}
				after = page.Next
			}
		}

		for wid := range w.workflows[key] {
			if _, err := w.validator.JobWorkflowStatus(ctx, key, wid); err != nil {
				w.failf("%s sweep after %s: JobWorkflowStatus(%s) refused: %v", w.label, op, wid, err)
			}
		}
	} else {
		for _, wid := range workflowIDs {
			if wid.IsZero() {
				continue
			}
			if _, err := w.validator.JobWorkflowStatus(ctx, key, wid); err != nil {
				w.failf("%s sweep after %s: JobWorkflowStatus(%s) refused: %v", w.label, op, wid, err)
			}
		}
	}

	var qAfter jobs.ExecutionID
	for {
		qPage, err := w.validator.JobQuarantined(ctx, key, jobs.QuarantineOptions{
			Limit: jobs.MaxListLimit,
			After: qAfter,
		})
		if err != nil {
			w.failf("%s sweep after %s: JobQuarantined refused: %v", w.label, op, err)
			break
		}
		if len(qPage.Records) != 0 {
			w.failf("%s sweep after %s: JobQuarantined reported %d quarantined record(s) (first=%s)", w.label, op, len(qPage.Records), qPage.Records[0].ID)
			break
		}
		if qPage.Next.IsZero() {
			break
		}
		qAfter = qPage.Next
	}
}

// Interface read methods: delegate directly without sweeping.

func (w *compatSweepBackend) DurableAcceptance() bool {
	return w.primary.DurableAcceptance()
}

func (w *compatSweepBackend) JobWakeup(key jobs.Key) <-chan struct{} {
	return w.primary.JobWakeup(key)
}

func (w *compatSweepBackend) JobInspect(ctx context.Context, key jobs.Key, id jobs.ExecutionID) (value.Optional[jobs.Record], error) {
	return w.primary.JobInspect(ctx, key, id)
}

func (w *compatSweepBackend) JobList(ctx context.Context, key jobs.Key, options jobs.ListOptions) (jobs.Page, error) {
	return w.primary.JobList(ctx, key, options)
}

func (w *compatSweepBackend) JobStats(ctx context.Context, key jobs.Key) (jobs.QueueStats, error) {
	return w.primary.JobStats(ctx, key)
}

func (w *compatSweepBackend) JobWorkflowStatus(ctx context.Context, key jobs.Key, id jobs.WorkflowID) (value.Optional[jobs.WorkflowStatus], error) {
	return w.primary.JobWorkflowStatus(ctx, key, id)
}

func (w *compatSweepBackend) JobQuarantined(ctx context.Context, key jobs.Key, options jobs.QuarantineOptions) (jobs.QuarantinePage, error) {
	return w.primary.JobQuarantined(ctx, key, options)
}

// Mutating operations: delegate to primary, then sweep through validator.

func (w *compatSweepBackend) JobEnqueue(ctx context.Context, key jobs.Key, envelope jobs.Envelope) (bool, error) {
	inserted, err := w.primary.JobEnqueue(ctx, key, envelope)
	if ctx.Err() == nil {
		w.sweep("JobEnqueue", key, []jobs.ExecutionID{envelope.ID()}, nil)
	}
	return inserted, err
}

func (w *compatSweepBackend) JobReserve(ctx context.Context, key jobs.Key, owner lease.Owner, ttl time.Duration) (value.Optional[jobs.Reservation], error) {
	found, err := w.primary.JobReserve(ctx, key, owner, ttl)
	if ctx.Err() == nil {
		var ids []jobs.ExecutionID
		if res, ok := found.Get(); ok {
			ids = []jobs.ExecutionID{res.Envelope.ID()}
		}
		w.sweep("JobReserve", key, ids, nil)
	}
	return found, err
}

func (w *compatSweepBackend) JobStart(ctx context.Context, key jobs.Key, proof jobs.Ownership) (uint32, error) {
	attempt, err := w.primary.JobStart(ctx, key, proof)
	if ctx.Err() == nil {
		w.sweep("JobStart", key, []jobs.ExecutionID{proof.ID()}, nil)
	}
	return attempt, err
}

func (w *compatSweepBackend) JobRenew(ctx context.Context, key jobs.Key, proof jobs.Ownership, ttl time.Duration) (jobs.LeaseStatus, error) {
	status, err := w.primary.JobRenew(ctx, key, proof, ttl)
	if ctx.Err() == nil {
		w.sweep("JobRenew", key, []jobs.ExecutionID{proof.ID()}, nil)
	}
	return status, err
}

func (w *compatSweepBackend) JobFinish(ctx context.Context, key jobs.Key, proof jobs.Ownership, result jobs.Result) (jobs.State, jobs.Reason, error) {
	state, reason, err := w.primary.JobFinish(ctx, key, proof, result)
	if ctx.Err() == nil {
		w.sweep("JobFinish", key, []jobs.ExecutionID{proof.ID()}, nil)
	}
	return state, reason, err
}

func (w *compatSweepBackend) JobCancel(ctx context.Context, key jobs.Key, target jobs.Target) (bool, error) {
	changed, err := w.primary.JobCancel(ctx, key, target)
	if ctx.Err() == nil {
		w.sweep("JobCancel", key, []jobs.ExecutionID{target.ID}, nil)
	}
	return changed, err
}

func (w *compatSweepBackend) JobWorkflow(ctx context.Context, key jobs.Key, workflow jobs.WorkflowEnvelope) (bool, error) {
	inserted, err := w.primary.JobWorkflow(ctx, key, workflow)
	if ctx.Err() == nil {
		members := workflow.Members()
		ids := make([]jobs.ExecutionID, 0, len(members))
		for _, member := range members {
			ids = append(ids, member.ID())
		}
		w.sweep("JobWorkflow", key, ids, []jobs.WorkflowID{workflow.ID()})
	}
	return inserted, err
}

func (w *compatSweepBackend) JobCancelWorkflow(ctx context.Context, key jobs.Key, id jobs.WorkflowID) (bool, error) {
	changed, err := w.primary.JobCancelWorkflow(ctx, key, id)
	if ctx.Err() == nil {
		w.sweep("JobCancelWorkflow", key, nil, []jobs.WorkflowID{id})
	}
	return changed, err
}

func (w *compatSweepBackend) JobRetry(ctx context.Context, key jobs.Key, request jobs.RetryRequest) (bool, error) {
	changed, err := w.primary.JobRetry(ctx, key, request)
	if ctx.Err() == nil {
		w.sweep("JobRetry", key, []jobs.ExecutionID{request.Target.ID}, nil)
	}
	return changed, err
}

func (w *compatSweepBackend) JobForget(ctx context.Context, key jobs.Key, target jobs.Target) (bool, error) {
	changed, err := w.primary.JobForget(ctx, key, target)
	if ctx.Err() == nil {
		w.sweep("JobForget", key, []jobs.ExecutionID{target.ID}, nil)
	}
	return changed, err
}

func (w *compatSweepBackend) JobForgetFailed(ctx context.Context, key jobs.Key, observed jobs.Record) (bool, error) {
	changed, err := w.primary.JobForgetFailed(ctx, key, observed)
	if ctx.Err() == nil {
		w.sweep("JobForgetFailed", key, []jobs.ExecutionID{observed.Envelope.ID()}, nil)
	}
	return changed, err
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
	wrapped := newCompatSweepBackend(t, label, primary, validator)
	// Registered after client.Close (LIFO) and before any worker.Stop so any
	// trailing maintenance write triggered by a read call is validated too.
	t.Cleanup(func() {
		if !t.Failed() {
			wrapped.sweepFull("cleanup", f.key)
		}
	})
	return jobtest.Fixture{
		Backend: wrapped,
		Key:     f.key,
		Advance: func(d time.Duration) {
			f.advance(t, d)
		},
		Expire: func(reservation jobs.Reservation) {
			raw, err := f.client.raw.HGet(t.Context(), f.keys[0], reservation.Envelope.ID().String()).Result()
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
			if _, err := f.client.raw.TxPipelined(t.Context(), func(pipe driver.Pipeliner) error {
				pipe.HSet(t.Context(), f.keys[0], reservation.Envelope.ID().String(), data)
				pipe.ZAdd(t.Context(), f.keys[2], driver.Z{Score: 1, Member: reservation.Envelope.ID().String()})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		},
	}
}

func TestRedisJobsV100ContractSweep(t *testing.T) {
	_ = integrationConfig(t)

	t.Run("current_to_v100", func(t *testing.T) {
		jobtest.Run(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
			return compatContractFixture(t, maxRetained, false)
		})
	})

	t.Run("v100_to_current", func(t *testing.T) {
		jobtest.RunWithoutExpiredLeaseFailureReport(t, func(t *testing.T, maxRetained int) jobtest.Fixture {
			return compatContractFixture(t, maxRetained, true)
		})
	})

	t.Run("negative_control_sweep_detects_incompatible_write", func(t *testing.T) {
		f := newV100CompatFixture(t)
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

		badCurrent, err := NewJobBackend(f.client, jobs.DefaultQueueConfig())
		if err != nil {
			t.Fatal(err)
		}
		badCurrent.script = badScript

		var mu sync.Mutex
		var failures []string
		wrapped := newCompatSweepBackend(t, "bad-current->v1.0.0", badCurrent, f.frozen)
		wrapped.fail = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			failures = append(failures, fmt.Sprintf(format, args...))
		}

		env := f.pending(t, 1, jobs.Options[jobtest.Payload]{}).Envelope()
		if inserted, err := wrapped.JobEnqueue(t.Context(), f.key, env); err != nil || !inserted {
			t.Fatalf("enqueue = (%t, %v)", inserted, err)
		}
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := wrapped.JobReserve(t.Context(), f.key, owner, compatLeaseTTL)
		res, ok := found.Get()
		if err != nil || !ok {
			t.Fatalf("reserve = (%t, %v)", ok, err)
		}
		if len(failures) != 0 {
			t.Fatalf("unexpected sweep failures before incompatible write: %v", failures)
		}

		status, err := wrapped.JobRenew(t.Context(), f.key, res.Ownership, compatLeaseTTL)
		if err != nil || !status.Owned {
			t.Fatalf("mutated current renew did not succeed: (%+v, %v)", status, err)
		}
		if len(failures) == 0 {
			t.Fatal("wrapper sweep failed to detect incompatible field written by JobRenew")
		}
		joined := strings.Join(failures, "\n")
		if !strings.Contains(joined, "after JobRenew") || !strings.Contains(joined, "JobInspect") {
			t.Fatalf("per-call sweep did not catch mutated JobRenew via JobInspect:\n%s", joined)
		}
		wrapped.sweepFull("cleanup", f.key)
		joined = strings.Join(failures, "\n")
		if !strings.Contains(joined, "JobQuarantined") {
			t.Fatalf("full cleanup sweep did not report quarantined record:\n%s", joined)
		}
	})
}
