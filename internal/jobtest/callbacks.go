package jobtest

import (
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
)

// callbacks covers workflow catch/finally jobs and the status API.
func callbacks(t *testing.T, makeFixture func(*testing.T) Fixture) {
	for _, fail := range []bool{true, false} {
		name := "all-succeed"
		if fail {
			name = "member-fails"
		}
		t.Run(name, func(t *testing.T) {
			f := makeFixture(t)
			ctx := t.Context()
			d := jobs.Define[Payload]("workflow.callback", 1, jobs.DefaultPolicy(f.Key.Queue()))
			capture := func(text string) jobs.Pending[Payload] {
				pending, err := d.Capture(ctx, Payload{Text: text}, jobs.Options[Payload]{})
				if err != nil {
					t.Fatal(err)
				}
				return pending
			}
			first, second, catch, finally := capture("first"), capture("second"), capture("catch"), capture("finally")
			group, err := jobs.NewBatch(first.Step(), second.Step())
			if err == nil {
				group, err = group.WithCatch(catch.Step())
			}
			if err == nil {
				group, err = group.WithFinally(finally.Step())
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := group.Envelope().MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			restored, err := jobs.DecodeWorkflow(encoded)
			if err != nil || !restored.Catch().IsSet() || !restored.Finally().IsSet() {
				t.Fatal("callbacks did not round-trip", err)
			}
			if ok, err := f.Backend.JobWorkflow(ctx, f.Key, restored); err != nil || !ok {
				t.Fatal(ok, err)
			}
			statuses, ok := f.Backend.(jobs.WorkflowStatusBackend)
			if !ok {
				t.Fatal("backend does not report workflow status")
			}
			status := func() jobs.WorkflowStatus {
				t.Helper()
				found, err := statuses.JobWorkflowStatus(ctx, f.Key, group.ID())
				value, present := found.Get()
				if err != nil || !present {
					t.Fatal("workflow status missing", err)
				}
				return value
			}
			if s := status(); s.Total != 2 || s.Pending != 2 || s.Finished() {
				t.Fatalf("initial status: %+v", s)
			}
			run := func(state jobs.State) jobs.ExecutionID {
				t.Helper()
				owner, err := lease.NewOwner()
				if err != nil {
					t.Fatal(err)
				}
				found, err := f.Backend.JobReserve(ctx, f.Key, owner, time.Minute)
				claim, ok := found.Get()
				if err != nil || !ok {
					t.Fatal("expected a released job", err)
				}
				if _, err := f.Backend.JobStart(ctx, f.Key, claim.Ownership); err != nil {
					t.Fatal(err)
				}
				result := jobs.Result{State: state}
				if state == jobs.Failed {
					result.Reason = jobs.HandlerFailed
				}
				if applied, _, err := f.Backend.JobFinish(ctx, f.Key, claim.Ownership, result); err != nil || applied == "" {
					t.Fatal(applied, err)
				}
				return claim.Envelope.ID()
			}
			ran := map[jobs.ExecutionID]bool{}
			ran[run(jobs.Succeeded)] = true
			outcome := jobs.Succeeded
			if fail {
				outcome = jobs.Failed
			}
			ran[run(outcome)] = true
			if !ran[first.Envelope().ID()] || !ran[second.Envelope().ID()] {
				t.Fatal("a callback ran before the members settled")
			}
			s := status()
			if s.Processed != 2 || s.Failed != fail || s.Finished() || fail && s.FailedJobs != 1 {
				t.Fatalf("settled status: %+v", s)
			}
			// Callbacks now run: catch only after a failure, finally always.
			expected := map[jobs.ExecutionID]bool{finally.Envelope().ID(): true}
			if fail {
				expected[catch.Envelope().ID()] = true
			}
			for range expected {
				id := run(jobs.Succeeded)
				if !expected[id] {
					t.Fatal("unexpected callback ran")
				}
			}
			owner, err := lease.NewOwner()
			if err != nil {
				t.Fatal(err)
			}
			if found, err := f.Backend.JobReserve(ctx, f.Key, owner, time.Minute); err != nil || found.IsSet() {
				t.Fatal("an untriggered callback was released", err)
			}
			if !status().Finished() {
				t.Fatal("workflow did not finish after its callbacks")
			}
			if !fail {
				found, err := f.Backend.JobInspect(ctx, f.Key, catch.Envelope().ID())
				record, _ := found.Get()
				if err != nil || record.State != jobs.Cancelled || record.History[len(record.History)-1].Reason != jobs.NotTriggered {
					t.Fatal("untriggered catch was not cancelled", err)
				}
			}
		})
	}
}

// catchOfOneJob covers the ends of a job that no handler and no finish reports: the
// catch job of its chain is the application's only news of them.
func catchOfOneJob(t *testing.T, makeFixture func(*testing.T) Fixture) {
	for name, test := range map[string]struct {
		end    func(*testing.T, Fixture, jobs.Envelope)
		state  jobs.State
		reason jobs.Reason
	}{
		"worker-lost-in-last-attempt": {func(t *testing.T, f Fixture, _ jobs.Envelope) {
			claim := reserveOne(t, f)
			if _, err := f.Backend.JobStart(t.Context(), f.Key, claim.Ownership); err != nil {
				t.Fatal(err)
			}
			f.Expire(claim)
		}, jobs.Failed, jobs.AttemptLimit},
		"cancelled-on-its-own": {func(t *testing.T, f Fixture, envelope jobs.Envelope) {
			if changed, err := f.Backend.JobCancel(t.Context(), f.Key, envelope.Target()); err != nil || !changed {
				t.Fatal(changed, err)
			}
		}, jobs.Cancelled, jobs.CancelRequested},
	} {
		t.Run(name, func(t *testing.T) {
			f := makeFixture(t)
			policy := jobs.DefaultPolicy(f.Key.Queue())
			policy.Attempts = 1
			d := jobs.Define[Payload]("workflow.catch-one", 1, policy)
			capture := func() jobs.Pending[Payload] {
				pending, err := d.Capture(t.Context(), Payload{}, jobs.Options[Payload]{})
				if err != nil {
					t.Fatal(err)
				}
				return pending
			}
			member, catch := capture(), capture()
			group, err := jobs.NewChain(member.Step())
			if err == nil {
				group, err = group.WithCatch(catch.Step())
			}
			if err != nil {
				t.Fatal(err)
			}
			if inserted, err := f.Backend.JobWorkflow(t.Context(), f.Key, group.Envelope()); err != nil || !inserted {
				t.Fatal(inserted, err)
			}
			test.end(t, f, member.Envelope())
			if claim := reserveOne(t, f); claim.Envelope.ID() != catch.Envelope().ID() {
				t.Fatal("the catch job was not released")
			}
			record := inspectOne(t, f, member.Envelope().ID())
			if record.State != test.state || record.History[len(record.History)-1].Reason != test.reason {
				t.Fatal("the job ended in another way", record.State, record.History)
			}
			if _, err := record.RetryToken(); !errors.Is(err, jobs.ErrNotRetryable) {
				t.Fatal("a job of a workflow can be retried on its own", err)
			}
		})
	}
}

// completionFailure covers both unsuccessful terminal states of a batch completion.
func completionFailure(t *testing.T, makeFixture func(*testing.T) Fixture) {
	for _, outcome := range []jobs.State{jobs.Failed, jobs.Cancelled} {
		t.Run(string(outcome), func(t *testing.T) {
			checkCompletionFailure(t, makeFixture(t), outcome)
		})
	}
}

func checkCompletionFailure(t *testing.T, f Fixture, outcome jobs.State) {
	t.Helper()
	ctx := t.Context()
	d := jobs.Define[Payload]("workflow.completion-failure", 1, jobs.DefaultPolicy(f.Key.Queue()))
	capture := func(text string) jobs.Pending[Payload] {
		pending, err := d.Capture(ctx, Payload{Text: text}, jobs.Options[Payload]{})
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	first, second, completion, catch, finally := capture("first"), capture("second"), capture("completion"), capture("catch"), capture("finally")
	group, err := jobs.NewBatch(first.Step(), second.Step())
	if err == nil {
		group, err = group.WithCompletion(completion.Step())
	}
	if err == nil {
		group, err = group.WithCatch(catch.Step())
	}
	if err == nil {
		group, err = group.WithFinally(finally.Step())
	}
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.Backend.JobWorkflow(ctx, f.Key, group.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	statuses, ok := f.Backend.(jobs.WorkflowStatusBackend)
	if !ok {
		t.Fatal("backend does not report workflow status")
	}
	status := func() jobs.WorkflowStatus {
		t.Helper()
		found, err := statuses.JobWorkflowStatus(ctx, f.Key, group.ID())
		s, present := found.Get()
		if err != nil || !present {
			t.Fatal("workflow status missing", err)
		}
		return s
	}
	run := func(state jobs.State) jobs.ExecutionID {
		t.Helper()
		claim := reserveOne(t, f)
		if _, err := f.Backend.JobStart(ctx, f.Key, claim.Ownership); err != nil {
			t.Fatal(err)
		}
		result := jobs.Result{State: state}
		if state == jobs.Failed {
			result.Reason = jobs.HandlerFailed
		}
		if applied, _, err := f.Backend.JobFinish(ctx, f.Key, claim.Ownership, result); err != nil || applied != state {
			t.Fatal(applied, err)
		}
		return claim.Envelope.ID()
	}
	ran := map[jobs.ExecutionID]bool{run(jobs.Succeeded): true, run(jobs.Succeeded): true}
	if !ran[first.Envelope().ID()] || !ran[second.Envelope().ID()] {
		t.Fatal("the completion ran before the steps settled")
	}
	wantFailed, wantCancelled := 1, 0
	if outcome == jobs.Cancelled {
		if record := inspectOne(t, f, completion.Envelope().ID()); record.State != jobs.Waiting {
			t.Fatalf("completion was not released after its steps succeeded: %s", record.State)
		}
		if changed, err := f.Backend.JobCancel(ctx, f.Key, completion.Envelope().Target()); err != nil || !changed {
			t.Fatal("could not cancel the completion", changed, err)
		}
		wantFailed, wantCancelled = 0, 1
	} else if id := run(jobs.Failed); id != completion.Envelope().ID() {
		t.Fatal("the completion was not released after its steps succeeded")
	}
	if s := status(); s.FailedJobs != wantFailed || s.Cancelled != wantCancelled || !s.Failed || s.Finished() {
		t.Errorf("workflow status after %s completion: %+v", outcome, s)
	}
	expected := map[jobs.ExecutionID]bool{catch.Envelope().ID(): true, finally.Envelope().ID(): true}
	for range len(expected) {
		id := run(jobs.Succeeded)
		if !expected[id] {
			t.Fatal("unexpected callback released")
		}
		delete(expected, id)
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	if found, err := f.Backend.JobReserve(ctx, f.Key, owner, time.Minute); err != nil || found.IsSet() {
		t.Fatal("a callback was released again", err)
	}
	if s := status(); !s.Failed || !s.Finished() {
		t.Fatalf("workflow status after callbacks: %+v", s)
	}
}
