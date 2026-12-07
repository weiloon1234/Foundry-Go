package jobtest

import (
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
)

func independentRetention(t *testing.T, f Fixture) {
	t.Helper()
	ctx := t.Context()
	finishNext := func() {
		t.Helper()
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := f.Backend.JobReserve(ctx, f.Key, owner, time.Minute)
		claim, ok := found.Get()
		if err != nil || !ok {
			t.Fatal("expected reservation", err)
		}
		if _, err := f.Backend.JobStart(ctx, f.Key, claim.Ownership); err != nil {
			t.Fatal(err)
		}
		if applied, _, err := f.Backend.JobFinish(ctx, f.Key, claim.Ownership, jobs.Result{State: jobs.Succeeded}); err != nil || applied != jobs.Succeeded {
			t.Fatal(applied, err)
		}
	}
	step := jobs.Define[Payload]("retention.step", 1, jobs.DefaultPolicy(f.Key.Queue()))
	pending, err := step.Capture(ctx, Payload{Text: "step"}, jobs.Options[Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	group, err := jobs.NewChain(pending.Step())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.Backend.JobWorkflow(ctx, f.Key, group.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	finishNext()
	independent := jobs.Define[Payload]("retention.independent", 1, jobs.DefaultPolicy(f.Key.Queue()))
	job, err := independent.Capture(ctx, Payload{}, jobs.Options[Payload]{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.Backend.JobEnqueue(ctx, f.Key, job.Envelope()); err != nil || !ok {
		t.Fatal(ok, err)
	}
	finishNext()
	if found, err := f.Backend.JobInspect(ctx, f.Key, job.Envelope().ID()); err != nil || found.IsSet() {
		t.Fatal("the independent record was retained", err)
	}
	statuses := f.Backend.(jobs.WorkflowStatusBackend)
	if status, err := statuses.JobWorkflowStatus(ctx, f.Key, group.Envelope().ID()); err != nil || !status.IsSet() {
		t.Fatal("the finished workflow was evicted while a newer independent record was retained", err)
	}
	if ok, err := f.Backend.JobWorkflow(ctx, f.Key, group.Envelope()); err != nil || ok {
		t.Fatal("the same workflow was accepted again after its status was evicted", ok, err)
	}
}
