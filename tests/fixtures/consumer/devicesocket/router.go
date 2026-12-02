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
func Registration(w *Workers, options ...h.RouteOption) (h.RouteRegistration, error) {
	return w.registration(w.Serve, options...)
}

func (w *Workers) registration(handle func(context.Context, WorkerIdentity, Socket) error, options ...h.RouteOption) (h.RouteRegistration, error) {
	// doc-example:begin plain-route
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/connect"), options...)
	invalid, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
	if err != nil {
		return h.RouteRegistration{}, err
	}
	limits := plain.DefaultLimits()
	limits.MaxMessageBytes = 1 << 20
	limits.MaxConnections, limits.MaxConnectionsPerIP = 96, 64
	limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 4<<20, 192<<20
	return h.HandlePlainWebSocket(route, w.admission(), limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), invalid, handle, h.Errors(w.failures.badProof, w.failures.revoked, w.failures.conflict, w.failures.quota)), nil
	// doc-example:end plain-route
}

// Router builds the fixture's independent static GET route.
func Router(w *Workers) (*h.Router, error) {
	reg, err := Registration(w)
	if err != nil {
		return nil, err
	}
	return h.NewRouter(reg, w.challengeRoute(), statusRoute())
}

const (
	supersededClose plain.CloseCode = 4001
	revokedClose    plain.CloseCode = 4003
)

func reject(c Socket, code wire.ErrorCode) error {
	frame, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: code})
	if err != nil {
		_ = c.Close(plain.PolicyViolation, "")
		return err
	}
	if code == wire.Superseded {
		return c.CloseWith(frame, supersededClose)
	}
	return c.CloseWith(frame, plain.PolicyViolation)
}

func statusRoute(options ...h.RouteOption) h.RouteRegistration {
	r := h.DefineRoute(h.RouteSpec{ID: "workers.status", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/status"), options...)
	ep := h.DefineEndpoint(r, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	return ep.Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
		return h.NoContent{}, nil
	})
}
