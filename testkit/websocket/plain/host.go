// Package plain exercises application WebSocket protocols, either against a
// handler through a prepared HTTP server over an in-process, TCP-addressed pipe
// (Start) or against a running address (DialURL).
package plain

import (
	"context"
	"errors"
	"log/slog"
	"net"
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
	host := &Host{listener.Addr().String(), server, &stdhttp.Client{Transport: transport}, cancel, t}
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

// Dial returns the first handshake response, including an HTTP refusal. Use
// Start and Dial for a handler running in the test's process, and DialURL for an
// application running on an address, such as testkit/application.RunHTTP.
func (h *Host) Dial(ctx context.Context, path string, headers stdhttp.Header) (*Peer, *stdhttp.Response, error) {
	p, res, err := dial(ctx, "ws://"+h.address+path, headers, h.client)
	if err != nil {
		return nil, res, err
	}
	h.t.Cleanup(func() { _ = p.Close() })
	return p, res, nil
}

// DialOption configures DialURL.
type DialOption func(*dialOptions) error

type dialOptions struct{ client *stdhttp.Client }

// WithHTTPClient dials through client instead of the default HTTP client, for
// example one that trusts a private CA behind a TLS front proxy. It must not be
// nil. Its redirect policy is not used: DialURL never follows a redirect.
func WithHTTPClient(client *stdhttp.Client) DialOption {
	return func(o *dialOptions) error {
		if client == nil {
			return fault.New(fault.Invalid, "plain WebSocket test HTTP client is nil")
		}
		o.client = client
		return nil
	}
}

// DialURL dials a plain WebSocket route at an http, https, ws or wss URL and
// returns the first handshake response, including an HTTP refusal or a redirect,
// which it does not follow. It sends no Origin or Sec-WebSocket-Protocol header
// unless headers contains one. The caller closes the returned Peer. Use it for an
// application running on an address, such as testkit/application.RunHTTP; use
// Start and Host.Dial for a handler in the test's process.
func DialURL(ctx context.Context, url string, headers stdhttp.Header, options ...DialOption) (*Peer, *stdhttp.Response, error) {
	var o dialOptions
	for _, option := range options {
		if option == nil {
			return nil, nil, fault.New(fault.Invalid, "plain WebSocket test dial option is nil")
		}
		if err := option(&o); err != nil {
			return nil, nil, err
		}
	}
	return dial(ctx, url, headers, o.client)
}

func dial(ctx context.Context, url string, headers stdhttp.Header, client *stdhttp.Client) (*Peer, *stdhttp.Response, error) {
	if client == nil {
		client = stdhttp.DefaultClient
	}
	// A redirect is itself the first handshake response. The rule is set on a
	// copy, so the caller's client is unchanged.
	first := *client
	first.CheckRedirect = func(*stdhttp.Request, []*stdhttp.Request) error { return stdhttp.ErrUseLastResponse }
	c, res, err := ws.Dial(ctx, url, &ws.DialOptions{HTTPClient: &first, HTTPHeader: headers})
	if err != nil {
		return nil, res, safeerror.Wrap("plain WebSocket test dial failed", err)
	}
	c.SetReadLimit(1 << 20)
	return &Peer{c}, res, nil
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

// Close closes the peer immediately without a WebSocket close handshake; a
// disconnected peer is harmless.
func (p *Peer) Close() error {
	// The transport reports net.ErrClosed once an earlier Close or a received
	// close frame has ended the connection.
	if err := p.socket.CloseNow(); !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

// CloseStatus returns the peer's transport close code, or -1 for other errors.
func CloseStatus(err error) int { return int(ws.CloseStatus(err)) }
