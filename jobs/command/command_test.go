package command_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/jobs"
	jobcommand "github.com/weiloon1234/Foundry-Go/jobs/command"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/lease"
	jobtest "github.com/weiloon1234/Foundry-Go/testkit/jobs"
)

type payload struct {
	Secret string `json:"secret"`
}

func TestCommandValidatesBeforeServiceStartup(t *testing.T) {
	for _, args := range [][]string{
		nil, {"jobs"}, {"jobs", "unknown"}, {"jobs", "retry"}, {"jobs", "inspect"},
		{"jobs", "failed", "--limit", "0"}, {"jobs", "failed", "--limit", "101"},
		{"jobs", "failed", "--queue", ""}, {"jobs", "failed", "--format", "xml"},
		{"jobs", "failed", "unexpected"}, {"jobs", "failed", "--connection", "not a name"},
		{"jobs", "inspect", "--id", "bad"}, {"jobs", "retry", "--token", "bad"},
		{"jobs", "retry-failed"}, {"jobs", "flush-failed"}, {"jobs", "clear"}, {"jobs", "forget"},
		{"jobs", "retry-failed", "--confirm", "--name", "work"}, {"jobs", "stats", "--id", "bad"},
		{"jobs", "quarantined", "--limit", "0"}, {"jobs", "quarantined", "--limit", "101"},
		{"jobs", "quarantined", "--after", "bad"}, {"jobs", "quarantined", "--confirm"},
		{"jobs", "quarantined", "--id", "bad"}, {"jobs", "quarantined", "--name", "work"},
		{"jobs", "quarantined", "--version", "1"}, {"jobs", "quarantined", "--token", "bad"},
	} {
		if _, err := jobcommand.Parse(args, io.Discard); err == nil {
			t.Fatal("invalid arguments accepted", args)
		}
	}
	if _, err := jobcommand.Parse([]string{"--help"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatal(err)
	}
	if err := (jobcommand.Command{}).Run(context.Background(), nil, io.Discard); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCommandRetryReconcilesOutputFailureAndNeverEmitsPayload(t *testing.T) {
	d := jobs.Define[payload]("commands.work", 1, jobs.DefaultPolicy("work"))
	declaration, err := d.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := jobtest.New(t, clock.System{}, declaration)
	connection, err := jobs.NewConnection(h.Dispatcher, "work")
	if err != nil {
		t.Fatal(err)
	}
	connections, err := jobs.NewConnections("primary", jobs.NamedConnection{Name: "primary", Value: connection})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := d.On(connection)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := bound.Dispatch(t.Context(), payload{Secret: "do-not-emit"}, jobs.Options[payload]{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := jobs.NewKey(h.Namespace, "work")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := lease.NewOwner()
	if err != nil {
		t.Fatal(err)
	}
	found, err := h.Backend.JobReserve(t.Context(), key, owner, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claim, ok := found.Get()
	if !ok {
		t.Fatal("job not found")
	}
	if _, err := h.Backend.JobStart(t.Context(), key, claim.Ownership); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Backend.JobFinish(t.Context(), key, claim.Ownership, jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed}); err != nil {
		t.Fatal(err)
	}
	parse := func(args ...string) jobcommand.Command {
		t.Helper()
		c, err := jobcommand.Parse(args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	var output bytes.Buffer
	c := parse("jobs", "failed", "--format", "json")
	if err := c.Run(t.Context(), connections, &output); err != nil {
		t.Fatal(err)
	}
	var page struct {
		Jobs []jobs.Summary `json:"jobs"`
	}
	if err := json.Unmarshal(output.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 1 || page.Jobs[0].RetryToken == "" || strings.Contains(output.String(), "do-not-emit") {
		t.Fatal("unsafe or incomplete inspection")
	}
	token := page.Jobs[0].RetryToken
	c = parse("jobs", "retry", "--id", receipt.ID.String(), "--token", string(token), "--format", "json")
	if err := c.Run(t.Context(), connections, failedWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("lost output error", err)
	}
	output.Reset()
	if err := c.Run(t.Context(), connections, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"changed":false`) || !strings.Contains(output.String(), `"acceptance":"confirmed"`) {
		t.Fatal("ambiguous operation was not reconciled")
	}
	foundRecord, err := bound.Inspect(t.Context(), receipt.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	record, ok := foundRecord.Get()
	if !ok || record.Retries != 1 || record.State != jobs.Waiting {
		t.Fatal("command replayed work")
	}
	c = parse("jobs", "failed", "--connection", "absent")
	if err := c.Run(t.Context(), connections, io.Discard); err == nil {
		t.Fatal("unknown connection fell back")
	}
	if _, err := jobcommand.Parse([]string{"jobs", "retry", "--id", receipt.ID.String()}, io.Discard); err == nil {
		t.Fatal("missing retry token accepted")
	}
}

func TestBulkQueueOperationsRetryFlushAndReportDepth(t *testing.T) {
	d := jobs.Define[payload]("commands.bulk", 1, jobs.DefaultPolicy("work"))
	declaration, err := d.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := jobtest.New(t, clock.System{}, declaration)
	connection, err := jobs.NewConnection(h.Dispatcher, "work")
	if err != nil {
		t.Fatal(err)
	}
	connections, err := jobs.NewConnections("primary", jobs.NamedConnection{Name: "primary", Value: connection})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := d.On(connection)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jobs.NewKey(h.Namespace, "work")
	if err != nil {
		t.Fatal(err)
	}
	fail := func() {
		t.Helper()
		if _, err := bound.Dispatch(t.Context(), payload{Secret: "do-not-emit"}, jobs.Options[payload]{}); err != nil {
			t.Fatal(err)
		}
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := h.Backend.JobReserve(t.Context(), key, owner, time.Minute)
		claim, ok := found.Get()
		if err != nil || !ok {
			t.Fatal("job not reserved", err)
		}
		if _, err := h.Backend.JobStart(t.Context(), key, claim.Ownership); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.Backend.JobFinish(t.Context(), key, claim.Ownership, jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		c, err := jobcommand.Parse(args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := c.Run(t.Context(), connections, &output); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output.String(), "do-not-emit") {
			t.Fatal("command emitted a payload")
		}
		return output.String()
	}
	fail()
	fail()
	var depth jobs.QueueStats
	if err := json.Unmarshal([]byte(run("jobs", "stats", "--format", "json")), &depth); err != nil || depth != (jobs.QueueStats{Failed: 2, Retained: 2}) {
		t.Fatalf("stats: %+v %v", depth, err)
	}
	if out := run("jobs", "retry-failed", "--confirm", "--format", "json"); !strings.Contains(out, `"matched":2`) || !strings.Contains(out, `"changed":2`) {
		t.Fatal("retry-failed", out)
	}
	if err := json.Unmarshal([]byte(run("jobs", "stats", "--format", "json")), &depth); err != nil || depth.Waiting != 2 || depth.Failed != 0 {
		t.Fatalf("retried jobs not waiting: %+v %v", depth, err)
	}
	if out := run("jobs", "clear", "--confirm", "--format", "json"); !strings.Contains(out, `"changed":2`) {
		t.Fatal("clear", out)
	}
	fail()
	if out := run("jobs", "flush-failed", "--confirm", "--format", "json"); !strings.Contains(out, `"changed":1`) {
		t.Fatal("flush-failed", out)
	}
	if err := json.Unmarshal([]byte(run("jobs", "stats", "--format", "json")), &depth); err != nil || depth.Failed != 0 || depth.Retained != 2 {
		t.Fatalf("flushed failures still retained: %+v %v", depth, err)
	}
}

func TestQuarantineCommandMemoryPage(t *testing.T) {
	d := jobs.Define[payload]("commands.quarantine", 1, jobs.DefaultPolicy("work"))
	declaration, err := d.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := jobtest.New(t, clock.System{}, declaration)
	connection, err := jobs.NewConnection(h.Dispatcher, "work")
	if err != nil {
		t.Fatal(err)
	}
	connections, err := jobs.NewConnections("primary", jobs.NamedConnection{Name: "primary", Value: connection})
	if err != nil {
		t.Fatal(err)
	}
	command, err := jobcommand.Parse([]string{"jobs", "quarantined", "--format", "json"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := command.Run(t.Context(), connections, &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != "{\"records\":[]}\n" {
		t.Fatal(output.String())
	}
}

// pausedForgetBackend holds JobForgetFailed until released, standing in for the gap
// between FlushFailed's page read and its per-record Forget.
type pausedForgetBackend struct {
	*memory.Backend
	entered chan struct{}
	release chan struct{}
}

func (b *pausedForgetBackend) JobForgetFailed(ctx context.Context, key jobs.Key, observed jobs.Record) (bool, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.Backend.JobForgetFailed(ctx, key, observed)
}

// Guide (docs/guides/jobs-operations.md): flush-failed removes independent
// failures only while each matches the failure that was listed. A job another operator retried, and a
// worker then completed successfully, between the page read and the forget is no
// longer a failed job: it must stay inspectable and keep deduplicating.
func TestFlushFailedDoesNotForgetAJobRetriedAndSucceededMeanwhile(t *testing.T) {
	d := jobs.Define[payload]("commands.flush.race", 1, jobs.DefaultPolicy("work"))
	declaration, err := d.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := jobtest.New(t, clock.System{}, declaration)
	paused := &pausedForgetBackend{Backend: h.Backend, entered: make(chan struct{}, 1), release: make(chan struct{})}
	dispatcher, err := jobs.NewDispatcher(paused, h.Registry, jobs.DefaultDispatchConfig(h.Namespace))
	if err != nil {
		t.Fatal(err)
	}
	key, err := jobs.NewKey(h.Namespace, "work")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := d.Dispatch(t.Context(), dispatcher, payload{Secret: "x"}, jobs.Options[payload]{})
	if err != nil {
		t.Fatal(err)
	}
	reserve := func() jobs.Ownership {
		t.Helper()
		owner, err := lease.NewOwner()
		if err != nil {
			t.Fatal(err)
		}
		found, err := h.Backend.JobReserve(t.Context(), key, owner, time.Minute)
		claim, ok := found.Get()
		if err != nil || !ok {
			t.Fatal("job not reserved", err)
		}
		if _, err := h.Backend.JobStart(t.Context(), key, claim.Ownership); err != nil {
			t.Fatal(err)
		}
		return claim.Ownership
	}
	finish := func(ownership jobs.Ownership, result jobs.Result) {
		t.Helper()
		if _, _, err := h.Backend.JobFinish(t.Context(), key, ownership, result); err != nil {
			t.Fatal(err)
		}
	}
	finish(reserve(), jobs.Result{State: jobs.Failed, Reason: jobs.HandlerFailed})
	page, err := dispatcher.List(t.Context(), "work", jobs.ListOptions{State: jobs.Failed, Limit: 10})
	if err != nil || len(page.Records) != 1 {
		t.Fatal("failed job not listed", err)
	}
	token, err := page.Records[0].RetryToken()
	if err != nil {
		t.Fatal(err)
	}
	flushed := make(chan struct {
		result jobs.BulkResult
		err    error
	}, 1)
	go func() {
		result, err := dispatcher.FlushFailed(t.Context(), "work", jobs.ListOptions{Limit: 10})
		flushed <- struct {
			result jobs.BulkResult
			err    error
		}{result, err}
	}()
	<-paused.entered // FlushFailed has read its page and is about to forget
	if changed, err := dispatcher.Retry(t.Context(), "work", jobs.RetryRequest{Target: page.Records[0].Envelope.Target(), Token: token}); err != nil || !changed {
		t.Fatal("concurrent retry did not apply", changed, err)
	}
	finish(reserve(), jobs.Result{State: jobs.Succeeded})
	close(paused.release)
	outcome := <-flushed
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	found, err := d.Inspect(t.Context(), dispatcher, receipt.ID, "work")
	if err != nil {
		t.Fatal(err)
	}
	record, ok := found.Get()
	if outcome.result.Changed != 0 || !ok || record.State != jobs.Succeeded {
		t.Fatalf("flush-failed forgot a job that had been retried and succeeded: changed=%d retained=%v", outcome.result.Changed, ok)
	}
}
