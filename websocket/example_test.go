package websocket_test

import (
	"context"
	"log"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// ExamplePublish declares a channel and one outgoing event, registers them and
// publishes to a room. A configured application returns the registrations from
// application.Builder.Realtime and takes the publisher from
// application.Services.RealtimePublisher.
func ExamplePublish() {
	ctx := context.Background()
	type ordersOwner struct{}
	orders := websocket.Public[ordersOwner]("orders", websocket.DefineRooms(http.StringPath[string]()))
	updated := websocket.DefineOutgoing(orders, "updated", contract.StringJSON[string]())

	if _, err := websocket.NewRegistry(websocket.Register(orders, updated.Registration())); err != nil {
		log.Fatal(err)
	}
	var source websocket.PublisherSource // obtained from application.Services.RealtimePublisher
	if _, err := websocket.Publish(ctx, source, orders, "order-100", updated, "shipped"); err != nil {
		log.Fatal(err)
	}
}
