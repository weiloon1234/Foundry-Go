package compilefail

import (
	"context"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func invalid(route h.Route[h.NoPath], handler func(context.Context, h.NoQuery, devicesocket.Socket) error) {
	_ = h.HandlePlainWebSocket[h.NoQuery, h.NoQuery, wire.WorkerFrame, wire.CoordinatorFrame](route, h.PlainAdmission[h.NoQuery, h.NoQuery]{}, plain.DefaultLimits(), wire.CoordinatorFrameJSON(), wire.WorkerFrameJSON(), wire.CoordinatorFrame{}, handler)
}
