package events_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/events"
)

// ExampleTopic_Dispatch declares a typed event and its listener, prepares a bus
// and dispatches to it. A configured application registers declarations with
// application.Builder.Events and takes the bus from application.Services.Events.
func ExampleTopic_Dispatch() {
	ctx := context.Background()
	type OrderPlaced struct{ Number string }
	placed := events.Define[OrderPlaced]("orders.placed", 1)

	declaration, err := placed.Declare(events.Listen("orders.log", func(_ context.Context, order OrderPlaced) error {
		log.Print(order.Number)
		return nil
	}))
	if err != nil {
		log.Fatal(err)
	}
	bus, err := events.Prepare(events.DefaultConfig(), declaration)
	if err != nil {
		log.Fatal(err)
	}
	if err := bus.Start(ctx); err != nil {
		log.Fatal(err)
	}
	defer func() { _ = bus.Close(ctx) }()

	if err := placed.Dispatch(ctx, bus, OrderPlaced{Number: "A-100"}); err != nil {
		log.Fatal(err)
	}
}
