package jobs_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// ExampleDefinition_Dispatch declares a typed job and its handler, then
// dispatches a payload. A configured application registers the definition with
// application.Job and application.Builder.Jobs, which build the dispatcher.
func ExampleDefinition_Dispatch() {
	ctx := context.Background()
	type Receipt struct{ Order string }
	send := jobs.Define[Receipt]("receipts.send", 1, jobs.DefaultPolicy("mail"))

	declaration, err := send.Declare(func(_ context.Context, receipt Receipt) error {
		log.Print(receipt.Order)
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		log.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		log.Fatal(err)
	}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "shop", Environment: "local"}))
	if err != nil {
		log.Fatal(err)
	}
	queued, err := send.Dispatch(ctx, dispatcher, Receipt{Order: "A-100"}, jobs.Options[Receipt]{})
	if err != nil {
		log.Fatal(err)
	}
	log.Print(queued)
}
