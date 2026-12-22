package schedule_test

import (
	"context"
	"log"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// ExampleNew declares a daily task and builds the scheduler that runs it. A
// configured application returns the declarations from
// application.Builder.Schedules instead.
func ExampleNew() {
	ctx := context.Background()
	prune, err := schedule.DailyAt("reports.prune", "03:00", time.UTC, func(_ context.Context, run schedule.Invocation) error {
		log.Print(run)
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
	registry, err := schedule.NewRegistry(prune)
	if err != nil {
		log.Fatal(err)
	}
	backend, err := memory.New(64)
	if err != nil {
		log.Fatal(err)
	}
	manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	scheduler, err := schedule.New(manager, registry, schedule.DefaultConfig("shop.scheduler"))
	if err != nil {
		log.Fatal(err)
	}
	if err := scheduler.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
