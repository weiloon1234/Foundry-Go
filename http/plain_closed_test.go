package http

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

// Each end tells the application its cause, and the metric counts it under the same name.
func TestPlainConnectionTellsWhyItEnded(t *testing.T) {
	message := []byte(`{"name":"x"}`)
	frames := func(op byte, data []byte, count int) func(*testing.T, *wirePeer, plainTestSocket, context.CancelFunc) {
		return func(t *testing.T, p *wirePeer, _ plainTestSocket, _ context.CancelFunc) {
			for range count {
				p.frame(t, op, true, data)
			}
		}
	}
	for _, test := range []struct {
		cause  plain.CloseCause
		limits func(*plain.Limits)
		end    func(*testing.T, *wirePeer, plainTestSocket, context.CancelFunc)
	}{
		{plain.PeerClosed, nil, frames(8, []byte{3, 232}, 1)},
		{plain.TransportLost, nil, func(_ *testing.T, p *wirePeer, _ plainTestSocket, _ context.CancelFunc) { _ = p.Conn.Close() }},
		{plain.ApplicationClosed, nil, func(t *testing.T, _ *wirePeer, c plainTestSocket, _ context.CancelFunc) {
			if err := c.Close(4001, "bye"); err != nil {
				t.Error(err)
			}
		}},
		{plain.Expired, nil, func(t *testing.T, _ *wirePeer, c plainTestSocket, _ context.CancelFunc) {
			if err := c.ExpireAfter(time.Second, StreamEventPayload{"bye"}, 4000); err != nil {
				t.Error(err)
			}
		}},
		{plain.PongTimeout, nil, func(*testing.T, *wirePeer, plainTestSocket, context.CancelFunc) {}},
		{plain.RateExceeded, func(l *plain.Limits) { l.MessagesPerSecond = 1 }, frames(1, message, 2)},
		{plain.AssemblyTimeout, nil, func(t *testing.T, p *wirePeer, _ plainTestSocket, _ context.CancelFunc) {
			p.frame(t, 1, false, message[:2])
		}},
		{plain.MessageTooLarge, func(l *plain.Limits) { l.MaxMessageBytes = 64 }, frames(1, []byte(`{"name":"`+strings.Repeat("x", 64)+`"}`), 1)},
		{plain.BinaryMessage, nil, frames(2, message, 1)},
		{plain.InvalidText, nil, frames(1, []byte{0xff}, 1)},
		{plain.MessageRejected, nil, frames(1, []byte(`{"unknown":true}`), 1)},
		{plain.ServerStopping, nil, func(_ *testing.T, _ *wirePeer, _ plainTestSocket, stop context.CancelFunc) { stop() }},
	} {
		t.Run(string(test.cause), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rec := observationRecorder(t)
				limits := plain.DefaultLimits()
				if test.limits != nil {
					test.limits(&limits)
				}
				sockets, ended := make(chan plainTestSocket, 1), make(chan [2]error, 1)
				router, err := NewRouter(socketRoute(limits, func(ctx context.Context, c plainTestSocket) error {
					sockets <- c
					for {
						_, err := c.Read()
						if err == nil {
							continue
						}
						if !errors.Is(err, fault.Closed) { // The message that ended the connection.
							_, err = c.Read()
						}
						ended <- [2]error{err, c.Send(ctx, StreamEventPayload{"late"})}
						return nil
					}
				}))
				if err != nil {
					t.Fatal(err)
				}
				pipe, stop := runPipeServer(t, observability.WithContext(t.Context(), rec), router)
				p := openWire(t, pipe)
				if response := p.request(t, "GET", "/workers/connect", upgradeHeaders); response.StatusCode != 101 {
					t.Fatal(response.Status)
				}
				go func() { _, _ = io.Copy(io.Discard, p.Reader) }()
				test.end(t, p, <-sockets, stop)
				for _, err := range <-ended {
					var closed *plain.ClosedError
					if !errors.As(err, &closed) || closed.Cause != test.cause || !errors.Is(err, fault.Closed) || err.Error() != "closed: plain WebSocket is closed" {
						t.Errorf("the connection ended with %v (%v)", err, closed)
					}
				}
				_ = p.Conn.Close()
				assertPlainSample(t, rec, "closes_total", string(test.cause), 1)
			})
		})
	}
}
