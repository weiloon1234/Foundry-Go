package devicesocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

var _ func(h.Route[h.NoPath], h.PlainAdmission[devicesocket.WorkerHeaders, devicesocket.WorkerIdentity], plain.Limits, contract.JSON[wire.WorkerFrame], contract.JSON[wire.CoordinatorFrame], wire.CoordinatorFrame, func(context.Context, devicesocket.WorkerIdentity, devicesocket.Socket) error, ...h.EndpointOption) h.RouteRegistration = h.HandlePlainWebSocket[devicesocket.WorkerHeaders, devicesocket.WorkerIdentity, wire.WorkerFrame, wire.CoordinatorFrame]

type expectedSocket interface {
	Read() (wire.WorkerFrame, error)
	Send(context.Context, wire.CoordinatorFrame) error
	SetDeadline(time.Time, wire.CoordinatorFrame, plain.CloseCode) error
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
	handler := func(context.Context, h.NoQuery, devicesocket.Socket) error { return nil }
	spec := h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}
	path := h.StaticPath("/workers/connect")
	route := h.DefineRoute(spec, path)
	bind := func(r h.Route[h.NoPath], l plain.Limits, f wire.CoordinatorFrame) h.RouteRegistration {
		return h.HandlePlainWebSocket(r, guestAdmission(), l, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), f, handler)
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
		invalid(t, h.HandlePlainWebSocket(route, guestAdmission(), limits, contract.DynamicJSON(), wire.CoordinatorFrameJSON(), final, func(context.Context, h.NoQuery, plain.Conn[json.RawMessage, wire.CoordinatorFrame]) error { return nil }))
	})
	t.Run("invalid descriptor", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, guestAdmission(), limits, contract.JSON[wire.WorkerFrame]{}, wire.CoordinatorFrameJSON(), final, handler))
	})
	t.Run("scalar output", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, guestAdmission(), limits, wire.WorkerFrameJSON(), contract.StringJSON[string](), "failure", func(context.Context, h.NoQuery, plain.Conn[wire.WorkerFrame, string]) error { return nil }))
	})
	t.Run("zero final", func(t *testing.T) { invalid(t, bind(route, limits, wire.CoordinatorFrame{})) })
	t.Run("oversized final", func(t *testing.T) { l := limits; l.MaxMessageBytes = 1; invalid(t, bind(route, l, final)) })
	t.Run("nil handler", func(t *testing.T) {
		invalid(t, h.HandlePlainWebSocket(route, guestAdmission(), limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), final, nil))
	})
	t.Run("limits", func(t *testing.T) {
		for _, mutate := range []func(*plain.Limits){
			func(l *plain.Limits) { l.MaxMessageBytes = 0 }, func(l *plain.Limits) { l.MaxMessageBytes = 1<<20 + 1 },
			func(l *plain.Limits) { l.InboundQueue = 65 }, func(l *plain.Limits) { l.OutboundQueue = 257 },
			func(l *plain.Limits) { l.MaxQueuedBytes = 2*l.MaxMessageBytes - 1 }, func(l *plain.Limits) { l.MaxTotalQueuedBytes = l.MaxQueuedBytes - 1 },
			func(l *plain.Limits) { l.MaxConnections = 65537 },
			func(l *plain.Limits) { l.MaxConnectionsPerIP = l.MaxConnections + 1 }, func(l *plain.Limits) { l.MessagesPerSecond = 257 },
			func(l *plain.Limits) { l.AssemblyTimeout = time.Millisecond },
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
	synctest.Test(t, func(t *testing.T) {
		result := make(chan error, 1)
		route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/connect"))
		final, _ := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
		router, err := h.NewRouter(h.HandlePlainWebSocket(route, guestAdmission(), plain.DefaultLimits(), wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), final, func(_ context.Context, _ h.NoQuery, c devicesocket.Socket) error {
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
			for _, code := range []plain.CloseCode{999, 1001, 1003, 1006, 1007, 1009, 1011, 1013, 3000, 3999, 5000, 65535} {
				for _, err := range []error{c.Close(code, ""), c.CloseWith(final, code), c.SetDeadline(time.Now().Add(time.Minute), final, code)} {
					if !errors.Is(err, fault.Invalid) {
						result <- errors.New("reserved close code accepted")
						return nil
					}
				}
			}
			result <- nil
			return nil
		}))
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
	})
}

func guestAdmission() h.PlainAdmission[h.NoQuery, h.NoQuery] {
	return h.PlainAdmission[h.NoQuery, h.NoQuery]{Headers: h.EmptyQuery(), Admit: func(context.Context, h.NoQuery) (h.NoQuery, error) { return h.NoQuery{}, nil }}
}

func TestApplicationCloseCodeVocabulary(t *testing.T) {
	l := plain.DefaultLimits()
	if l.PongTimeoutCode != 1006 {
		t.Fatal("unexpected default pong timeout code", l.PongTimeoutCode)
	}
	for n := 0; n < 1<<16; n++ {
		c := plain.CloseCode(n)
		private := n >= 4000 && n <= 4999
		if (c.Validate() == nil) != (n == 1000 || n == 1008 || private) {
			t.Fatal("invalid application code classification", n)
		}
		l.PongTimeoutCode = c
		if (l.Validate() == nil) != (n == 1006 || private) {
			t.Fatal("invalid heartbeat code classification", n)
		}
	}
}
