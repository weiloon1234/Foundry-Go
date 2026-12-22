package websocket_one

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/contract"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

type Owner struct{}

var channel = websocket.Public[Owner]("probe.orders", websocket.DefineRooms(foundryhttp.StringPath[string]()))
var updated = websocket.DefineOutgoing(channel, "updated", contract.StringJSON[string]())
var inspect = websocket.DefineIncoming(channel, "inspect", contract.StringJSON[string]())

func Registry() (*websocket.Registry, error) {
	incoming := inspect.Handle(func(context.Context, websocket.MessageContext[string, websocket.Anonymous], string) error { return nil })
	return websocket.NewRegistry(websocket.Register(channel, incoming, updated.Registration()))
}

func Publish(ctx context.Context, source websocket.PublisherSource, room, payload string) error {
	_, err := websocket.Publish(ctx, source, channel, room, updated, payload)
	return err
}
