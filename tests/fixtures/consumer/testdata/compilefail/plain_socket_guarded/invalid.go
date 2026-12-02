package compilefail

import (
	"context"
	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type Worker struct{}

func invalid(route h.Route[h.NoPath], binding h.GuardBinding[Worker], rule h.AccessRule[Worker], handler func(context.Context, devicesocket.Socket) error) {
	_ = h.HandlePlainWebSocket[wire.WorkerFrame, wire.CoordinatorFrame](h.RouteAuthenticated(route, binding, rule), plain.DefaultLimits(), wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), wire.CoordinatorFrame{}, handler)
}
