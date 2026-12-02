// Package plain exercises application WebSocket protocols through a prepared
// HTTP server over an in-process, TCP-addressed pipe.
package plain

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"testing"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Host owns one server and the transport used for its test peers.
type Host struct {
	address string
	server  *h.Server
	client  *stdhttp.Client
	cancel  context.CancelFunc
	t       testing.TB
}

// Start prepares and runs the supplied handler. Cleanup closes dialed peers
// before joining the actual server lifetime.
func Start(t testing.TB, handler stdhttp.Handler, config h.ServerConfig, options ...h.ServerOption) *Host {
	t.Helper()
	server, err := h.Prepare(handler, config, slog.New(slog.DiscardHandler), options...)
	if err != nil {
		t.Fatal(err)
	}
	listener := httplisten.NewPipe()
	ctx, cancel := context.WithCancel(httplisten.WithListener(t.Context(), listener))
	transport := &stdhttp.Transport{DialContext: listener.DialContext}
	host := &Host{listener.Addr().String(), server, &stdhttp.Client{Transport: transport, CheckRedirect: func(*stdhttp.Request, []*stdhttp.Request) error { return stdhttp.ErrUseLastResponse }}, cancel, t}
	t.Cleanup(func() { cancel(); transport.CloseIdleConnections(); <-server.Done() })
	go func() { _ = server.Run(ctx) }()
	if _, err := server.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	return host
}

// Stop begins server drain.
func (h *Host) Stop() { h.cancel() }

// Done closes when the server has stopped and every admitted owner has exited.
func (h *Host) Done() <-chan struct{} { return h.server.Done() }

// Dial returns the first handshake response, including an HTTP refusal.
func (h *Host) Dial(ctx context.Context, path string, headers stdhttp.Header) (*Peer, *stdhttp.Response, error) {
	c, res, err := ws.Dial(ctx, "ws://"+h.address+path, &ws.DialOptions{HTTPClient: h.client, HTTPHeader: headers})
	if err != nil {
		return nil, res, safeerror.Wrap("plain WebSocket test dial failed", err)
	}
	c.SetReadLimit(1 << 20)
	p := &Peer{c}
	h.t.Cleanup(func() { _ = p.Close() })
	return p, res, nil
}

// Peer is the client side of a successful test upgrade.
type Peer struct{ socket *ws.Conn }

// SendText writes data in one WebSocket text message.
func (p *Peer) SendText(ctx context.Context, data []byte) error {
	return p.socket.Write(ctx, ws.MessageText, data)
}

// ReadText reads one message and returns fault.Invalid for a non-text message.
func (p *Peer) ReadText(ctx context.Context) ([]byte, error) {
	kind, data, err := p.socket.Read(ctx)
	if err != nil {
		return nil, err
	}
	if kind != ws.MessageText {
		return nil, safeerror.NewFault(fault.Invalid, "expected plain WebSocket text message")
	}
	return data, nil
}

// Close closes the peer immediately without a WebSocket close handshake.
func (p *Peer) Close() error { return p.socket.CloseNow() }

// CloseStatus returns the peer's transport close code, or -1 for other errors.
func CloseStatus(err error) int { return int(ws.CloseStatus(err)) }
