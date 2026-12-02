package compilefail

import (
	"context"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func invalid(route h.Route[h.NoPath], w *devicesocket.Workers) {
	a := h.PlainAdmission[devicesocket.WorkerHeaders, devicesocket.WorkerIdentity]{Headers: devicesocket.WorkerHeaderFields(), Admit: func(context.Context, h.NoQuery) (devicesocket.WorkerIdentity, error) {
		return devicesocket.WorkerIdentity{}, nil
	}}
	_ = h.HandlePlainWebSocket[devicesocket.WorkerHeaders, devicesocket.WorkerIdentity, wire.WorkerFrame, wire.CoordinatorFrame](route, a, plain.DefaultLimits(), wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), wire.CoordinatorFrame{}, w.Serve)
}
