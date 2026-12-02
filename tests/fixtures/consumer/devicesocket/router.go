// Package devicesocket registers a signed worker protocol on an independent router.
package devicesocket

import (
	"context"

	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type Socket = plain.Conn[wire.WorkerFrame, wire.CoordinatorFrame]

// Registration binds a worker handler for standalone or configured assembly.
func Registration(handle func(context.Context, Socket) error, options ...h.RouteOption) (h.RouteRegistration, error) {
	// doc-example:begin plain-route
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/connect"), options...)
	invalid, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
	if err != nil {
		return h.RouteRegistration{}, err
	}
	limits := plain.DefaultLimits()
	limits.MaxMessageBytes = 1 << 20
	limits.MaxConnections, limits.MaxUnauthenticated, limits.MaxConnectionsPerIP = 96, 16, 64
	limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 4<<20, 192<<20
	return h.HandlePlainWebSocket(route, limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), invalid, handle), nil
	// doc-example:end plain-route
}

// Router builds the fixture's independent static GET route.
func Router(handle func(context.Context, Socket) error) (*h.Router, error) {
	reg, err := Registration(handle)
	if err != nil {
		return nil, err
	}
	return h.NewRouter(reg)
}

func reject(c Socket, code wire.ErrorCode) error {
	frame, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: code})
	if err != nil {
		_ = c.Close(plain.PolicyViolation, "")
		return err
	}
	return c.CloseWith(frame, plain.PolicyViolation)
}
