package compilefail

import (
	"context"
	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func invalid(route h.Route[h.NoPath], handler func(context.Context, plain.Conn[wire.CoordinatorFrame, wire.WorkerFrame]) error) {
	_ = h.HandlePlainWebSocket[wire.WorkerFrame, wire.CoordinatorFrame](route, plain.DefaultLimits(), wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), wire.CoordinatorFrame{}, handler)
}
