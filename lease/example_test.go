package lease_test

import (
	"context"
	"log"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
)

// ExampleDeclaration_Bind declares a resource family once and runs work while
// this process owns one resource. Applications take the manager from
// application.Services.Leases.
func ExampleDeclaration_Bind() {
	ctx := context.Background()
	reports := lease.Define("report.build", keyspace.StringKeys[string]())

	backend, err := memory.New(1024)
	if err != nil {
		log.Fatal(err)
	}
	manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	leases, err := reports.Bind(manager)
	if err != nil {
		log.Fatal(err)
	}
	acquired, err := leases.With(ctx, "monthly", 30*time.Second, time.Second, func(owned context.Context) error {
		return owned.Err() // do the work under the ownership context
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(acquired)
}
