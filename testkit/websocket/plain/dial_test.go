package plain_test

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/contract"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	wsplain "github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type Message struct {
	Name string `json:"name"`
}

var denied = h.DefineError("denied", 409, "Denied.")

func messageJSON() contract.JSON[Message] {
	typ := reflect.TypeFor[Message]()
	root := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSON[Message](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "name", Type: "text", Required: true}}},
		{ID: "text", Kind: contract.StringKind},
	}})
}

// serve runs a composed server on a real loopback address and returns its URL.
func serve(t *testing.T, admit func(context.Context, h.NoQuery) (int, error)) string {
	t.Helper()
	route := h.DefineRoute(h.RouteSpec{ID: "echo.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/echo"))
	d := messageJSON()
	reg := h.HandlePlainWebSocket(route, h.PlainAdmission[h.NoQuery, int]{Headers: h.EmptyQuery(), Admit: admit}, wsplain.DefaultLimits(), d, d, Message{"invalid"},
		func(_ context.Context, _ int, c wsplain.Conn[Message, Message]) error {
			in, err := c.Read()
			if err != nil {
				return err
			}
			return c.CloseWith(Message{"echo " + in.Name}, wsplain.PolicyViolation)
		}, h.Errors(denied))
	router, err := h.NewRouter(reg)
	if err != nil {
		t.Fatal(err)
	}
	config := h.DefaultServerConfig()
	config.Address = "127.0.0.1:0"
	server, err := h.Prepare(router, config, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-server.Done() })
	go func() { _ = server.Run(ctx) }()
	address, err := server.Ready(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return "http://" + address + "/echo"
}

func allow(context.Context, h.NoQuery) (int, error) { return 1, nil }

func TestDialURLRoundTripAndCloseStatus(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peer, res, err := plain.DialURL(ctx, serve(t, allow), nil)
	if err != nil || res.StatusCode != 101 {
		t.Fatal("upgrade failed", err)
	}
	defer peer.Close()
	if err := peer.SendText(ctx, []byte(`{"name":"a"}`)); err != nil {
		t.Fatal(err)
	}
	data, err := peer.ReadText(ctx)
	if err != nil || string(data) != `{"name":"echo a"}` {
		t.Fatal("unexpected reply", string(data), err)
	}
	_, err = peer.ReadText(ctx)
	if got := plain.CloseStatus(err); got != int(wsplain.PolicyViolation) {
		t.Fatal("unexpected close status", got, err)
	}
	if err := peer.Close(); err != nil {
		t.Fatal("closing a disconnected peer failed", err)
	}
}

func TestDialURLReturnsARedirectWithoutFollowingIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var followed atomic.Bool
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if r.URL.Path != "/next" {
			stdhttp.Redirect(w, r, "/next", stdhttp.StatusFound)
			return
		}
		followed.Store(true)
		if c, err := ws.Accept(w, r, nil); err == nil {
			_ = c.CloseNow()
		}
	}))
	defer server.Close()
	client := server.Client()
	for _, options := range [][]plain.DialOption{nil, {plain.WithHTTPClient(client)}} {
		peer, res, err := plain.DialURL(ctx, server.URL+"/first", nil, options...)
		if err == nil || peer != nil || res == nil || res.StatusCode != stdhttp.StatusFound || followed.Load() {
			t.Fatal("redirect was followed", res, err)
		}
		res.Body.Close()
	}
	if client.CheckRedirect != nil {
		t.Fatal("caller's HTTP client was changed")
	}
}

func TestDialURLRefusalBeforeUpgrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	url := serve(t, func(context.Context, h.NoQuery) (int, error) { return 0, denied })
	peer, res, err := plain.DialURL(ctx, url, nil)
	if err == nil || peer != nil || res == nil || res.StatusCode != 409 {
		t.Fatal("refusal not reported", res, err)
	}
	res.Body.Close()
}

func TestDialURLSendsCallerOriginAndIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	headers := stdhttp.Header{"Origin": {"https://example.test"}}
	peer, res, err := plain.DialURL(ctx, serve(t, allow), headers)
	if err == nil || peer != nil || res == nil || res.StatusCode < 400 || res.StatusCode > 499 {
		t.Fatal("origin was not refused", res, err)
	}
	res.Body.Close()
}

func TestDialURLTLSWithHTTPClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var origin, protocol string
	server := httptest.NewTLSServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		origin, protocol = r.Header.Get("Origin"), r.Header.Get("Sec-WebSocket-Protocol")
		c, err := ws.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = c.Close(ws.StatusNormalClosure, "")
	}))
	defer server.Close()
	if _, _, err := plain.DialURL(ctx, server.URL, nil); err == nil {
		t.Fatal("untrusted certificate was accepted")
	}
	peer, res, err := plain.DialURL(ctx, strings.Replace(server.URL, "https://", "wss://", 1), nil, plain.WithHTTPClient(server.Client()))
	if err != nil || res.StatusCode != 101 {
		t.Fatal("TLS upgrade failed", err)
	}
	defer peer.Close()
	if _, err := peer.ReadText(ctx); plain.CloseStatus(err) != 1000 {
		t.Fatal("unexpected close", err)
	}
	if origin != "" || protocol != "" {
		t.Fatal("default dial sent Origin or subprotocol", origin, protocol)
	}
	if _, _, err := plain.DialURL(ctx, server.URL, nil, plain.WithHTTPClient(nil)); err == nil {
		t.Fatal("nil client accepted")
	}
}
