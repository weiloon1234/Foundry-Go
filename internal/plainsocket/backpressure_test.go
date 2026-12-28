package plainsocket_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdhttp "net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

// tightLimits leaves room for one queued message and a heartbeat far shorter
// than the pauses, so every limit is reached many times.
func tightLimits() plain.Limits {
	limits := plain.DefaultLimits()
	limits.Backpressure = true
	limits.InboundQueue = 1
	limits.MaxMessageBytes = 512
	limits.MaxQueuedBytes = 3 * limits.MaxMessageBytes
	limits.MessagesPerSecond = 5
	limits.PingInterval = 100 * time.Millisecond
	limits.PongTimeout = 50 * time.Millisecond
	return limits
}

// read keeps the peer answering pings and returns the final close status.
func read(p *hostkit.Peer) <-chan int {
	status := make(chan int, 1)
	go func() {
		for {
			if _, err := p.ReadText(context.Background()); err != nil {
				status <- hostkit.CloseStatus(err)
				return
			}
		}
	}()
	return status
}

func TestBackpressureSlowsBulkInputWithoutLosingMessages(t *testing.T) {
	for _, test := range []struct {
		name        string
		rate, size  int
		first, each time.Duration
		least       time.Duration
	}{
		{name: "rate", rate: 5, size: 20, least: 7 * time.Second},
		{name: "slow handler", rate: 10_000, size: 480, first: time.Minute, each: 300 * time.Millisecond, least: time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const messages = 40
				limits := tightLimits()
				limits.MessagesPerSecond = test.rate
				failed := make(chan error, 1)
				host, p, c := limitedHost(t, limits, func(ctx context.Context, c terminalSocket) error {
					time.Sleep(test.first)
					for i := range messages {
						in, err := c.Read()
						if err != nil || !strings.HasPrefix(in.Label, fmt.Sprintf("%d.", i)) {
							failed <- fmt.Errorf("message %d: %q %w", i, in.Label, err)
							return nil
						}
						time.Sleep(test.each)
					}
					failed <- nil
					return nil
				})
				status := read(p)
				started := time.Now()
				for i := range messages {
					label := fmt.Sprintf("%d.", i)
					label += strings.Repeat("x", test.size-len(label))
					if err := p.SendText(t.Context(), []byte(`{"label":"`+label+`"}`)); err != nil {
						t.Fatal(i, err)
					}
				}
				if err := <-failed; err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(started); elapsed < test.least {
					t.Fatal("input was not paused", elapsed)
				}
				if code := <-status; code != 1000 {
					t.Fatal("bulk peer was closed with", code)
				}
				host.Stop()
				<-host.Done()
				if owners, bytes := plainsocket.Ownership(c); owners != 0 || bytes != 0 {
					t.Fatal("paused input leaked ownership", owners, bytes)
				}
			})
		})
	}
}

// A handler that is behind on its input can always send: waiting input never
// takes the credit of one outgoing message.
func TestBackpressureKeepsCreditForOneAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := tightLimits()
		limits.MessagesPerSecond = 10_000
		limits.InboundQueue = 3
		limits.MaxQueuedBytes = 5 * limits.MaxMessageBytes
		done := make(chan error, 1)
		_, p, _ := limitedHost(t, limits, func(ctx context.Context, c terminalSocket) error {
			for range 20 {
				// Long enough for the input to fill every slot again.
				time.Sleep(time.Second)
				in, err := c.Read()
				if err == nil {
					time.Sleep(time.Second)
					err = c.Send(ctx, in)
				}
				if err != nil {
					done <- err
					return nil
				}
			}
			done <- nil
			return nil
		})
		status := read(p)
		frame := []byte(`{"label":"` + strings.Repeat("y", 490) + `"}`)
		for range 20 {
			if err := p.SendText(t.Context(), frame); err != nil {
				t.Fatal(err)
			}
		}
		if err, code := <-done, <-status; err != nil || code != 1000 {
			t.Fatal("answer was refused while input waited", code, err)
		}
	})
}

func TestBackpressureNeedsRoomForInputAndOutput(t *testing.T) {
	limits := tightLimits()
	if err := limits.Validate(); err != nil {
		t.Fatal(err)
	}
	limits.MaxQueuedBytes--
	if err := limits.Validate(); !errors.Is(err, fault.Invalid) {
		t.Fatal("accepted a budget that can starve output", err)
	}
	limits.Backpressure = false
	if err := limits.Validate(); err != nil {
		t.Fatal("the budget rule reached ordinary endpoints", err)
	}
}

func TestBackpressureKeepsCreditForInputAndOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := tightLimits()
		limits.MessagesPerSecond = 10_000
		done := make(chan error, 1)
		_, p, _ := limitedHost(t, limits, func(ctx context.Context, c terminalSocket) error {
			for range 100 {
				in, err := c.Read()
				if err != nil {
					done <- err
					return nil
				}
				for c.Send(ctx, in) != nil {
					if ctx.Err() != nil {
						done <- ctx.Err()
						return nil
					}
					time.Sleep(time.Millisecond)
				}
			}
			done <- nil
			return nil
		})
		status := read(p)
		frame := []byte(`{"label":"` + strings.Repeat("y", 490) + `"}`)
		for range 100 {
			if err := p.SendText(t.Context(), frame); err != nil {
				t.Fatal(err)
			}
		}
		if err, code := <-done, <-status; err != nil || code != 1000 {
			t.Fatal("echo lost its connection", code, err)
		}
	})
}

func TestBackpressureStillFindsDeadPeersAndStops(t *testing.T) {
	t.Run("idle peer that answers no ping", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			failed := make(chan error, 1)
			limitedHost(t, tightLimits(), func(_ context.Context, c terminalSocket) error {
				_, err := c.Read()
				failed <- err
				return nil
			})
			started := time.Now()
			if err := <-failed; !errors.Is(err, fault.Closed) || time.Since(started) > time.Second {
				t.Fatal("dead peer was kept", time.Since(started), err)
			}
		})
	})
	t.Run("shutdown while paused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			limits := tightLimits()
			host, p, c := limitedHost(t, limits, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
			read(p)
			go func() {
				for p.SendText(context.Background(), []byte(`{"label":"a"}`)) == nil {
				}
			}()
			time.Sleep(10 * time.Second)
			synctest.Wait()
			if owners, _ := plainsocket.Ownership(c); owners != 1 {
				t.Fatal("paused peer was closed")
			}
			started := time.Now()
			host.Stop()
			<-host.Done()
			if elapsed := time.Since(started); elapsed > limits.CloseTimeout {
				t.Fatal("paused input delayed shutdown", elapsed)
			}
			if owners, bytes := plainsocket.Ownership(c); owners != 0 || bytes != 0 {
				t.Fatal("shutdown leaked ownership", owners, bytes)
			}
		})
	})
}

// Peers that start a message and never finish it hold what they sent, and not the size that the message may have:
// otherwise a few kilobytes of each lock out every other client of the server.
func TestUnfinishedMessagesHoldOnlyWhatArrived(t *testing.T) {
	limits := plain.DefaultLimits()
	limits.Backpressure = true
	limits.MaxMessageBytes, limits.MaxTerminalBytes = 1<<20, 4<<10
	limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 4<<20, 4<<20
	dial, sockets, _ := rawHost(t, limits, func(ctx context.Context, c terminalSocket) error {
		for {
			in, err := c.Read()
			if err != nil {
				return nil
			}
			if err := c.Send(ctx, in); err != nil {
				return err
			}
		}
	})
	const peers, part = 8, 5000
	for range peers {
		w, err := dial().Writer(t.Context(), ws.MessageText)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, strings.Repeat("x", part)); err != nil {
			t.Fatal(err)
		}
	}
	p, c := dial(), <-sockets
	if err := p.Write(t.Context(), ws.MessageText, []byte(`{"label":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	if _, got, err := p.Read(t.Context()); err != nil || string(got) != `{"label":"hello"}` {
		t.Fatalf("a client beside unfinished messages got %q: %v", got, err)
	}
	if _, bytes := plainsocket.Ownership(c); bytes > (peers+2)*(limits.MaxTerminalBytes+2*part) {
		t.Fatal("unfinished messages hold ", bytes, " bytes")
	}
}

// A client that sends its whole message before it reads the answer that waits for it still gets that answer, and
// learns why the server ends the connection.
func TestSharedLimitReachedMidMessageStillSendsTheCloseCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.Backpressure = true
		limits.MaxMessageBytes, limits.MaxTerminalBytes = 64<<10, 4<<10
		limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 256<<10, 256<<10
		dial, sockets, _ := rawHost(t, limits, untilClosed)
		p, c := dial(), <-sockets
		answer := strings.Repeat("a", 20<<10)
		if err := c.Send(t.Context(), HeldDTO{answer}); err != nil {
			t.Fatal(err)
		}
		for range 3 { // These hold 180 KiB of the 256 KiB that all connections share.
			w, err := dial().Writer(t.Context(), ws.MessageText)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, strings.Repeat("x", 60<<10)); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		if err := p.Write(t.Context(), ws.MessageText, []byte(`{"label":"`+strings.Repeat("y", 63<<10)+`"}`)); err != nil {
			t.Fatal("the client was cut while it sent: ", err)
		}
		if _, got, err := p.Read(t.Context()); err != nil || !strings.Contains(string(got), answer) {
			t.Fatal("the client lost its answer: ", err)
		}
		if _, _, err := p.Read(t.Context()); ws.CloseStatus(err) != ws.StatusTryAgainLater {
			t.Fatal("the client did not get 1013: ", err)
		}
	})
}

// Answers that are sent while a message arrives do not take the room of that message.
func TestAnswersLeaveRoomForTheArrivingMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.Backpressure = true
		limits.InboundQueue, limits.MaxMessageBytes, limits.MaxQueuedBytes = 1, 16<<10, 48<<10
		got := make(chan error, 1)
		dial, sockets, _ := rawHost(t, limits, func(ctx context.Context, c terminalSocket) error {
			_, err := c.Read()
			got <- err
			return untilClosed(ctx, c)
		})
		p, c := dial(), <-sockets
		w, err := p.Writer(t.Context(), ws.MessageText)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, `{"label":"`+strings.Repeat("x", 5000)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := c.Send(t.Context(), HeldDTO{strings.Repeat("a", 7<<10)}); err != nil {
			t.Fatal(err)
		}
		if err := c.Send(t.Context(), HeldDTO{strings.Repeat("b", 15<<10)}); !errors.Is(err, fault.Overloaded) {
			t.Fatal("a second answer took the room of the arriving message: ", err)
		}
		go func() {
			for {
				if _, _, err := p.Read(context.Background()); err != nil {
					return
				}
			}
		}()
		if _, err := io.WriteString(w, strings.Repeat("y", 11000)+`"}`); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-got; err != nil {
			t.Fatal("the message was lost: ", err)
		}
	})
}

// closingHost serves one socket to a client that can finish the close handshake.
// The returned function shuts the server down.
func closingHost(t *testing.T, limits plain.Limits, handle func(context.Context, terminalSocket) error) (*ws.Conn, terminalSocket, context.CancelFunc) {
	t.Helper()
	dial, sockets, cancel := rawHost(t, limits, handle)
	return dial(), <-sockets, cancel
}

// rawHost serves clients of the transport library, which can also send a part of a message.
func rawHost(t *testing.T, limits plain.Limits, handle func(context.Context, terminalSocket) error) (dial func() *ws.Conn, sockets <-chan terminalSocket, cancel context.CancelFunc) {
	t.Helper()
	desc := heldDescriptor()
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers"))
	socket := make(chan terminalSocket, 16)
	reg := h.HandlePlainWebSocket(route, guestAdmission(), limits, desc, desc, HeldDTO{"invalid"}, func(ctx context.Context, _ h.NoQuery, c terminalSocket) error { socket <- c; return handle(ctx, c) })
	router, err := h.NewRouter(reg)
	if err != nil {
		t.Fatal(err)
	}
	server, err := h.Prepare(router, h.DefaultServerConfig(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	listener := httplisten.NewPipe()
	ctx, cancel := context.WithCancel(httplisten.WithListener(t.Context(), listener))
	transport := &stdhttp.Transport{DialContext: listener.DialContext}
	t.Cleanup(func() { cancel(); transport.CloseIdleConnections(); <-server.Done() })
	go func() { _ = server.Run(ctx) }()
	if _, err := server.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	return func() *ws.Conn {
		t.Helper()
		peer, _, err := ws.Dial(t.Context(), "ws://"+listener.Addr().String()+"/workers", &ws.DialOptions{HTTPClient: &stdhttp.Client{Transport: transport}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.CloseNow() })
		return peer
	}, socket, cancel
}

// A close frame follows the messages sent before it, so Read delivers them,
// the one being decoded included, although the peer is already gone. An
// application that then closes the socket ends that input, and so does the
// server's shutdown.
func TestPeerCloseKeepsReceivedMessagesReadable(t *testing.T) {
	const held = "held at close"
	for _, test := range []struct {
		name     string
		close    bool
		shutdown bool
		want     []string
	}{
		{name: "read to the end", want: []string{held, "tail"}},
		{name: "application close", close: true, want: []string{held}},
		{name: "server shutdown", shutdown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				block := &barrier{make(chan struct{}), make(chan struct{})}
				decoderBarriers.Store(held, block)
				defer decoderBarriers.Delete(held)
				release := sync.OnceFunc(func() { close(block.release) })
				defer release()
				limits := plain.DefaultLimits()
				limits.Backpressure = true
				type delivered struct {
					labels []string
					err    error
				}
				result := make(chan delivered, 1)
				peer, c, shutdown := closingHost(t, limits, func(_ context.Context, c terminalSocket) error {
					var got delivered
					for got.err == nil {
						var in HeldDTO
						if in, got.err = c.Read(); got.err == nil {
							got.labels = append(got.labels, in.Label)
							if test.close {
								got.err = c.Close(plain.NormalClosure, "")
							}
						}
					}
					result <- got
					return nil
				})
				for _, label := range []string{held, "tail"} {
					if err := peer.Write(t.Context(), ws.MessageText, []byte(`{"label":"`+label+`"}`)); err != nil {
						t.Fatal(err)
					}
				}
				<-block.entered
				if err := peer.Close(ws.StatusNormalClosure, ""); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if test.shutdown {
					shutdown()
					synctest.Wait()
				}
				release()
				got := <-result
				if !slices.Equal(got.labels, test.want) || !errors.Is(got.err, fault.Closed) {
					t.Fatal("unexpected input after peer close", got.labels, got.err)
				}
				synctest.Wait()
				if owners, bytes := plainsocket.Ownership(c); owners != 0 || bytes != 0 {
					t.Fatal("received input leaked ownership", owners, bytes)
				}
			})
		})
	}
}
