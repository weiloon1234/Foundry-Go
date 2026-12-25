package application_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/events"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

func TestBuildWarnsOncePerJobWithUnconsumedPolicyQueue(t *testing.T) {
	const warning = "job policy queue is not consumed"
	constructor := func(application.Services) (jobs.Handler[assemblyPayload], error) {
		return func(context.Context, assemblyPayload) error { return nil }, nil
	}
	for _, tc := range []struct {
		name       string
		driver     infrastructure.JobDriver
		worker     bool
		subscribed []jobs.Subscription
		warnings   int
	}{
		{"connection default", infrastructure.MemoryJobs, true, nil, 1},
		{"subscribed", infrastructure.MemoryJobs, true, []jobs.Subscription{{Queue: "default", Weight: 1}, {Queue: "reports", Weight: 1}}, 0},
		{"inline", infrastructure.SyncJobs, false, nil, 0},
		{"producer only", infrastructure.MemoryJobs, false, nil, 0},
	} {
		s := settings()
		connection := infrastructure.DefaultJobConnectionSettings()
		connection.Driver = tc.driver
		s.Services.Jobs.Connections = infrastructure.JobConnections{"default": connection}
		s.Worker.Enabled, s.Worker.Config.Queues = tc.worker, tc.subscribed
		var logs bytes.Buffer
		app, err := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).Jobs(
			application.Job(jobs.Define[assemblyPayload]("assembly.reports", 1, jobs.DefaultPolicy("reports")), constructor),
			application.Job(jobs.Define[assemblyPayload]("assembly.plain", 1, jobs.DefaultPolicy("default")), constructor),
		).Build(t.Context())
		if err != nil {
			t.Fatal(tc.name, err)
		}
		output := logs.String()
		stop(t, app)
		if strings.Count(output, warning) != tc.warnings {
			t.Fatal(tc.name, output)
		}
		if tc.warnings == 1 && (!strings.Contains(output, "job=assembly.reports") || !strings.Contains(output, "policy_queue=reports") || !strings.Contains(output, "worker_queues=default")) {
			t.Fatal(tc.name, output)
		}
	}
}

// Definition.On ignores the policy queue, so a worker that consumes every policy
// queue can still miss the queue that On and the framework's own jobs use.
func TestBuildWarnsAboutAnUnconsumedDefaultQueue(t *testing.T) {
	const warning = "default queue is not consumed"
	reports := application.Job(jobs.Define[assemblyPayload]("assembly.reports", 1, jobs.DefaultPolicy("reports")), func(application.Services) (jobs.Handler[assemblyPayload], error) {
		return func(context.Context, assemblyPayload) error { return nil }, nil
	})
	only := []jobs.Subscription{{Queue: "reports", Weight: 1}}
	for _, tc := range []struct {
		name         string
		worker       bool
		subscribed   []jobs.Subscription
		declarations []application.JobDeclaration
		warnings     int
	}{
		{"policy queue only", true, only, []application.JobDeclaration{reports}, 1},
		{"both queues", true, append([]jobs.Subscription{{Queue: "default", Weight: 1}}, only...), []application.JobDeclaration{reports}, 0},
		{"connection default", true, nil, []application.JobDeclaration{reports}, 0},
		{"producer only", false, only, []application.JobDeclaration{reports}, 0},
		{"job on another connection", true, only, []application.JobDeclaration{reports.On("other")}, 0},
		{"listeners without a job", true, only, nil, 0},
	} {
		s := settings()
		connection := infrastructure.DefaultJobConnectionSettings()
		connection.Driver = infrastructure.MemoryJobs
		s.Services.Jobs.Connections = infrastructure.JobConnections{"default": connection, "other": connection}
		s.Worker.Enabled, s.Worker.Config.Queues = tc.worker, tc.subscribed
		s.Features.Events.Enabled, s.Features.Events.QueuedListeners, s.Features.Events.ListenerQueue = true, true, "reports"
		var logs bytes.Buffer
		app, err := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).Jobs(tc.declarations...).Build(t.Context())
		if err != nil {
			t.Fatal(tc.name, err)
		}
		output := logs.String()
		stop(t, app)
		if strings.Count(output, warning) != tc.warnings || tc.warnings == 1 && (!strings.Contains(output, "default_queue=default") || !strings.Contains(output, "worker_queues=reports")) {
			t.Fatal(tc.name, output)
		}
	}
}

// An event outbox delivers through the default queue without a declared job.
func TestBuildWarnsAboutTheUnconsumedDefaultQueueOfAnEventOutbox(t *testing.T) {
	s := eventOutboxSettings()
	s.Worker.Enabled, s.Worker.Config.Queues = true, []jobs.Subscription{{Queue: "reports", Weight: 1}}
	delete(s.Features.Outbox.Events, "secondary")
	var logs bytes.Buffer
	app, err := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).
		Events(application.EventOutbox(foundation.NewKey[*events.Outbox]("fixture.publications"), "publications")).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	output := logs.String()
	stop(t, app)
	if strings.Count(output, "default queue is not consumed") != 1 {
		t.Fatal(output)
	}
}

func TestBuildWarnsAboutAnUnconsumedListenerQueue(t *testing.T) {
	const warning = "queue of queued event listeners is not consumed"
	for _, tc := range []struct {
		name       string
		queued     bool
		subscribed []jobs.Subscription
		warnings   int
	}{
		{"connection default", true, nil, 1},
		{"subscribed", true, []jobs.Subscription{{Queue: "default", Weight: 1}, {Queue: "listeners", Weight: 1}}, 0},
		{"inline listeners", false, nil, 0},
	} {
		s := settings()
		connection := infrastructure.DefaultJobConnectionSettings()
		connection.Driver = infrastructure.MemoryJobs
		s.Services.Jobs.Connections = infrastructure.JobConnections{"default": connection}
		s.Worker.Enabled, s.Worker.Config.Queues = true, tc.subscribed
		s.Features.Events.Enabled, s.Features.Events.QueuedListeners, s.Features.Events.ListenerQueue = true, tc.queued, "listeners"
		var logs bytes.Buffer
		app, err := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).Build(t.Context())
		if err != nil {
			t.Fatal(tc.name, err)
		}
		output := logs.String()
		stop(t, app)
		if strings.Count(output, warning) != tc.warnings || tc.warnings == 1 && (!strings.Contains(output, "listener_queue=listeners") || !strings.Contains(output, "worker_queues=default")) {
			t.Fatal(tc.name, output)
		}
	}
}
