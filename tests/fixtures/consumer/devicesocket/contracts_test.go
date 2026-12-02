package devicesocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

var _ func(h.Route[h.NoPath], plain.Limits, contract.JSON[wire.WorkerFrame], contract.JSON[wire.CoordinatorFrame], wire.CoordinatorFrame, func(context.Context, devicesocket.Socket) error) h.RouteRegistration = h.HandlePlainWebSocket[wire.WorkerFrame, wire.CoordinatorFrame]

type expectedSocket interface {
	Read() (wire.WorkerFrame, error)
	Send(context.Context, wire.CoordinatorFrame) error
	MarkAuthenticated() error
	SetDeadline(time.Time, wire.CoordinatorFrame) error
	CloseWith(wire.CoordinatorFrame, plain.CloseCode) error
	Close(plain.CloseCode, string) error
}

var _ expectedSocket = devicesocket.Socket(nil)
var _ devicesocket.Socket = expectedSocket(nil)

func TestDeclarationValueChecks(t *testing.T) {
	limits := plain.DefaultLimits()
	final, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
	if err != nil {
		t.Fatal(err)
	}
	handler := func(context.Context, devicesocket.Socket) error { return nil }
	spec := h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}
	path := h.StaticPath("/workers/connect")
	route := h.DefineRoute(spec, path)
	bind := func(r h.Route[h.NoPath], l plain.Limits, f wire.CoordinatorFrame) h.RouteRegistration {
		return h.HandlePlainWebSocket(r, l, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), f, handler)
	}
	invalid := func(t *testing.T, reg h.RouteRegistration) {
		t.Helper()
		if _, err := h.NewRouter(reg); !errors.Is(err, fault.Invalid) {
			t.Fatal("expected invalid registration", err)
		}
	}
	t.Run("POST", func(t *testing.T) {
		post := spec
		post.Method = h.POST
		r := h.DefineRoute(post, path)
		invalid(t, bind(r, limits, final))
	})
	t.Run("guarded", func(t *testing.T) {
		guarded := spec
		guarded.Access = h.Guarded
		r := h.DefineRoute(guarded, path)
		invalid(t, bind(r, limits, final))
	})
	t.Run("bound parameter on NoPath", func(t *testing.T) {
		param := h.Param("id", h.StringPath[string](), func(*h.NoPath) *string { panic("static path validation should precede formatting") })
		r := h.DefineRoute(spec, h.DefinePath("/workers/{id}", param))
		invalid(t, bind(r, limits, final))
	})
	t.Run("dynamic", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, limits, contract.DynamicJSON(), wire.CoordinatorFrameJSON(), final, func(context.Context, plain.Conn[json.RawMessage, wire.CoordinatorFrame]) error { return nil }))
	})
	t.Run("invalid descriptor", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, limits, contract.JSON[wire.WorkerFrame]{}, wire.CoordinatorFrameJSON(), final, handler))
	})
	t.Run("scalar output", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, limits, wire.WorkerFrameJSON(), contract.StringJSON[string](), "failure", func(context.Context, plain.Conn[wire.WorkerFrame, string]) error { return nil }))
	})
	t.Run("zero final", func(t *testing.T) { invalid(t, bind(route, limits, wire.CoordinatorFrame{})) })
	t.Run("oversized final", func(t *testing.T) { l := limits; l.MaxMessageBytes = 1; invalid(t, bind(route, l, final)) })
	t.Run("nil handler", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), final, nil))
	})
	t.Run("limits", func(t *testing.T) {
		for _, mutate := range []func(*plain.Limits){
			func(l *plain.Limits) { l.MaxMessageBytes = 0 }, func(l *plain.Limits) { l.MaxMessageBytes = 1<<20 + 1 },
			func(l *plain.Limits) { l.InboundQueue = 65 }, func(l *plain.Limits) { l.OutboundQueue = 257 },
			func(l *plain.Limits) { l.MaxQueuedBytes = 2*l.MaxMessageBytes - 1 }, func(l *plain.Limits) { l.MaxTotalQueuedBytes = l.MaxQueuedBytes - 1 },
			func(l *plain.Limits) { l.MaxConnections = 65537 }, func(l *plain.Limits) { l.MaxUnauthenticated = l.MaxConnections + 1 },
			func(l *plain.Limits) { l.MaxConnectionsPerIP = l.MaxConnections + 1 }, func(l *plain.Limits) { l.MessagesPerSecond = 257 },
			func(l *plain.Limits) { l.AssemblyTimeout = time.Millisecond }, func(l *plain.Limits) { l.ProofTimeout = time.Minute + 1 },
			func(l *plain.Limits) { l.PingInterval = 6 * time.Minute }, func(l *plain.Limits) { l.PongTimeout = 0 },
			func(l *plain.Limits) { l.WriteTimeout = time.Minute + 1 }, func(l *plain.Limits) { l.CloseTimeout = 0 },
		} {
			l := limits
			mutate(&l)
			invalid(t, bind(route, l, final))
		}
	})
	router, err := h.NewRouter(bind(route, limits, final))
	if err != nil {
		t.Fatal(err)
	}
	cfg := h.DefaultServerConfig()
	cfg.ShutdownTimeout = limits.CloseTimeout - time.Nanosecond
	if _, err = h.Prepare(router, cfg, slog.New(slog.DiscardHandler)); !errors.Is(err, fault.Invalid) {
		t.Fatal("close budget exceeded listener grace", err)
	}
}

func TestInvalidCloseValuesLeaveSocketOpen(t *testing.T) {
	result := make(chan error, 1)
	router, err := devicesocket.Router(func(_ context.Context, c devicesocket.Socket) error {
		if _, exposed := c.(interface{ Release() }); exposed {
			result <- errors.New("session exposes listener ownership")
			return nil
		}
		for _, err := range []error{
			c.Close(plain.CloseCode(1001), ""), c.Close(plain.NormalClosure, strings.Repeat("x", 124)),
			c.Close(plain.NormalClosure, string([]byte{0xff})), c.CloseWith(wire.CoordinatorFrame{}, plain.CloseCode(0)),
		} {
			if !errors.Is(err, fault.Invalid) {
				result <- errors.New("invalid close status or reason accepted")
				return nil
			}
		}
		result <- c.MarkAuthenticated()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	host := hostkit.Start(t, router, h.DefaultServerConfig())
	p, _, err := host.Dial(t.Context(), "/workers/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	_, err = p.ReadText(t.Context())
	if hostkit.CloseStatus(err) != 1000 {
		t.Fatal("invalid argument sealed the socket", err)
	}
}
