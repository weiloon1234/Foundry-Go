package application_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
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
