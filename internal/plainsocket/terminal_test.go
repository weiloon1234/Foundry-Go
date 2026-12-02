package plainsocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

var encoderBarriers sync.Map

func (v HeldDTO) MarshalJSON() ([]byte, error) {
	switch v.Label {
	case "panic":
		panic("codec failure")
	case "exit":
		runtime.Goexit()
	}
	if b, ok := encoderBarriers.Load(v.Label); ok {
		gate := b.(*barrier)
		close(gate.entered)
		<-gate.release
		return nil, errors.New("obsolete encoder failed")
	}
	type fields HeldDTO
	return json.Marshal(fields(v))
}

type terminalSocket = plain.Conn[HeldDTO, HeldDTO]

func terminalHost(t *testing.T, handle func(context.Context, terminalSocket) error) (*hostkit.Host, *hostkit.Peer, terminalSocket) {
	t.Helper()
	limits := plain.DefaultLimits()
	limits.OutboundQueue = 2
	limits.MaxMessageBytes = 512
	limits.MaxQueuedBytes = 4 * limits.MaxMessageBytes
	desc := heldDescriptor()
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers"))
	socket := make(chan terminalSocket, 1)
	reg := h.HandlePlainWebSocket(route, limits, desc, desc, HeldDTO{"invalid"}, func(ctx context.Context, c terminalSocket) error { socket <- c; return handle(ctx, c) })
	router, err := h.NewRouter(reg)
	if err != nil {
		t.Fatal(err)
	}
	host := hostkit.Start(t, router, h.DefaultServerConfig())
	p, _, err := host.Dial(t.Context(), "/workers", nil)
	if err != nil {
		t.Fatal(err)
	}
	return host, p, <-socket
}
func expectFrames(t *testing.T, p *hostkit.Peer, code int, want ...string) {
	t.Helper()
	for _, label := range want {
		data, err := p.ReadText(t.Context())
		var got HeldDTO
		if err != nil || json.Unmarshal(data, &got) != nil || got.Label != label {
			t.Fatalf("expected %q, got %s (%v)", label, data, err)
		}
	}
	_, err := p.ReadText(t.Context())
	if got := hostkit.CloseStatus(err); got != code {
		t.Fatalf("close %d, want %d", got, code)
	}
}
func TestTerminalQueueOrder(t *testing.T) {
	for _, event := range []string{"final", "discard", "provisional return", "authenticated return", "expiry", "drain"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				end := make(chan struct{})
				host, p, c := terminalHost(t, func(ctx context.Context, c terminalSocket) error {
					select {
					case <-end:
					case <-ctx.Done():
					}
					return nil
				})
				if event == "authenticated return" || event == "expiry" {
					if err := c.MarkAuthenticated(); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.Send(t.Context(), HeldDTO{"first"}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if err := c.Send(t.Context(), HeldDTO{"second"}); err != nil {
					t.Fatal(err)
				}
				if err := c.Send(t.Context(), HeldDTO{"overflow"}); !errors.Is(err, fault.Overloaded) {
					t.Fatal("overfull ordinary queue", err)
				}
				switch event {
				case "final":
					if err := c.CloseWith(HeldDTO{"last"}, plain.PolicyViolation); err != nil {
						t.Fatal(err)
					}
					if err := c.Close(plain.NormalClosure, ""); err != nil {
						t.Fatal(err)
					}
					if err := c.CloseWith(HeldDTO{"loser"}, plain.NormalClosure); !errors.Is(err, fault.Closed) {
						t.Fatal(err)
					}
					expectFrames(t, p, 1008, "first", "second", "last")
				case "discard":
					if err := c.Close(plain.NormalClosure, ""); err != nil {
						t.Fatal(err)
					}
					expectFrames(t, p, 1000, "first")
				case "expiry":
					if err := c.SetDeadline(time.Now().Add(time.Second), HeldDTO{"expiry"}); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Second)
					expectFrames(t, p, 1008, "first", "second", "expiry")
				case "authenticated return":
					close(end)
					expectFrames(t, p, 1000, "first", "second")
				case "provisional return":
					close(end)
					expectFrames(t, p, 1008, "first", "second")
				case "drain":
					host.Stop()
					expectFrames(t, p, 1001, "first", "second")
				}
			})
		})
	}
}

func TestDeadlinePreparationOwnsPermitAndCredit(t *testing.T) {
	for _, winner := range []string{"shorter", "expiry", "final"} {
		t.Run(winner, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
				if err := c.MarkAuthenticated(); err != nil {
					t.Fatal(err)
				}
				gate := &barrier{make(chan struct{}), make(chan struct{})}
				encoderBarriers.Store("slow", gate)
				defer encoderBarriers.Delete("slow")
				release := sync.OnceFunc(func() { close(gate.release) })
				defer release()
				until := time.Now().Add(time.Second)
				res := make(chan error, 1)
				go func() { res <- c.SetDeadline(until, HeldDTO{"slow"}) }()
				<-gate.entered
				if err := c.SetDeadline(until, HeldDTO{"equal"}); !errors.Is(err, fault.Overloaded) {
					t.Fatal("unfinished equal deadline", err)
				}
				switch winner {
				case "shorter":
					if err := c.SetDeadline(until.Add(-time.Millisecond), HeldDTO{"shorter"}); !errors.Is(err, fault.Overloaded) {
						t.Fatal("shorter deadline did not fail closed", err)
					}
					expectFrames(t, p, 1008)
				case "expiry":
					time.Sleep(time.Second)
					expectFrames(t, p, 1008)
				case "final":
					if err := c.CloseWith(HeldDTO{"new"}, plain.NormalClosure); err != nil {
						t.Fatal(err)
					}
					expectFrames(t, p, 1000, "new")
				}
				synctest.Wait()
				if owners, _, credit := plainsocket.Ownership(c); owners != 1 || credit != 1024 {
					t.Fatalf("lost superseded encoder: %d owners, %d credit", owners, credit)
				}
				release()
				if err := <-res; !errors.Is(err, fault.Closed) {
					t.Fatal("obsolete encoder published", err)
				}
				synctest.Wait()
				if owners, _, credit := plainsocket.Ownership(c); owners != 0 || credit != 0 {
					t.Fatalf("leaked encoder: %d owners, %d credit", owners, credit)
				}
			})
		})
	}
}

func TestEscapedSendOwnsItsReservationThroughClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
		block := &barrier{make(chan struct{}), make(chan struct{})}
		encoderBarriers.Store("pending send", block)
		defer encoderBarriers.Delete("pending send")
		release := sync.OnceFunc(func() { close(block.release) })
		defer release()
		result := make(chan error, 1)
		go func() { result <- c.Send(t.Context(), HeldDTO{"pending send"}) }()
		<-block.entered
		if err := c.Send(t.Context(), HeldDTO{"competitor"}); !errors.Is(err, fault.Overloaded) {
			t.Fatal("ordinary encoder permit lost", err)
		}
		if err := c.CloseWith(HeldDTO{"final"}, plain.NormalClosure); err != nil {
			t.Fatal(err)
		}
		expectFrames(t, p, 1000, "final")
		host.Stop()
		synctest.Wait()
		if owners, _, credit := plainsocket.Ownership(c); owners != 1 || credit != 1024 {
			t.Fatal("physical close released an active encoder", owners, credit)
		}
		release()
		if err := <-result; !errors.Is(err, fault.Closed) {
			t.Fatal("pending send published after seal", err)
		}
		<-host.Done()
		if owners, _, credit := plainsocket.Ownership(c); owners != 0 || credit != 0 {
			t.Fatal("leaked ordinary encoder", owners, credit)
		}
	})
}

func TestSendIsolatesInternalCodecFailure(t *testing.T) {
	for _, label := range []string{"panic", "exit"} {
		t.Run(label, func(t *testing.T) {
			_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
			if err := c.Send(t.Context(), HeldDTO{label}); err == nil {
				t.Fatal("unexpected success from failed codec")
			}
			expectFrames(t, p, 1011)
		})
	}
}
