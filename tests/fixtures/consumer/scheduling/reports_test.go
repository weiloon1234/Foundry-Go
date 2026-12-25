package scheduling_test

import "github.com/weiloon1234/Foundry-Go"

import (
	"context"
	"errors"
	"testing"
	"time"

	"foundry.test/consumer/scheduling"

	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/testkit"
	scheduletest "github.com/weiloon1234/Foundry-Go/testkit/schedule"
)

type reportService struct{ calls chan time.Time }

func (r reportService) BuildDaily(_ context.Context, at time.Time) error { r.calls <- at; return nil }

func TestSchedulerKernelUsesConsumerServiceAndExplicitZone(t *testing.T) {
	backend, err := memory.New(64)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "consumer", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background())
	clock := testkit.NewClock(time.Date(2026, 9, 15, 18, 59, 0, 0, time.UTC))
	wake := make(chan struct{}, 1)
	config := schedule.DefaultConfig("reports")
	config.Clock = clock
	config.Wake = wake
	reports := reportService{calls: make(chan time.Time, 1)}
	app, err := foundry.New().Register(scheduling.Module(reports, manager, config)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := foundation.Resolve(app.Services(), scheduling.SchedulerKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx, foundation.Scheduler) }()
	testkit.Eventually(t, 3*time.Second, func() error {
		if !scheduler.Snapshot().Leader {
			return errors.New("the scheduler does not lead")
		}
		return nil
	})
	clock.Advance(time.Minute)
	wake <- struct{}{}
	select {
	case at := <-reports.calls:
		if !at.Equal(time.Date(2026, 9, 15, 19, 0, 0, 0, time.UTC)) {
			t.Fatal("schedule interpreted wrong timezone")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("schedule did not invoke domain service")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler kernel did not drain")
	}
}

// doc-example:begin test-schedule

func TestDailyReportIsBuiltAtThreeInKualaLumpur(t *testing.T) {
	reports := reportService{calls: make(chan time.Time, 1)}
	declaration, err := scheduling.ReportSchedule(reports)
	if err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 9, 15, 19, 0, 0, 0, time.UTC) // 03:00 in Kuala Lumpur
	run := scheduletest.Start(t, due.Add(-time.Hour), declaration)
	run.AdvanceTo(due)
	run.AwaitState(scheduling.DailyReport, due, schedule.Succeeded)
	if at := <-reports.calls; !at.Equal(due) {
		t.Fatal("the report was built for the wrong day", at)
	}
}

// doc-example:end test-schedule
