package plainsocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	"github.com/weiloon1234/Foundry-Go/testkit"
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
		if v.Label != "new" {
			return nil, errors.New("obsolete encoder failed")
		}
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
	return limitedHost(t, limits, handle)
}

func limitedHost(t *testing.T, limits plain.Limits, handle func(context.Context, terminalSocket) error) (*hostkit.Host, *hostkit.Peer, terminalSocket) {
	t.Helper()
	desc := heldDescriptor()
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers"))
	socket := make(chan terminalSocket, 1)
	reg := h.HandlePlainWebSocket(route, guestAdmission(), limits, desc, desc, HeldDTO{"invalid"}, func(ctx context.Context, _ h.NoQuery, c terminalSocket) error { socket <- c; return handle(ctx, c) })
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
	for _, event := range []string{"final", "failed final", "discard", "open return", "error", "panic", "Goexit", "expiry", "zero expiry", "negative expiry", "drain"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				end := make(chan struct{})
				host, p, c := terminalHost(t, func(ctx context.Context, c terminalSocket) error {
					select {
					case <-end:
						switch event {
						case "error":
							return errors.New("handler failure")
						case "panic":
							panic("handler panic")
						case "Goexit":
							runtime.Goexit()
						}
					case <-ctx.Done():
					}
					return nil
				})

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
				case "failed final":
					if err := c.CloseWith(HeldDTO{"panic"}, plain.NormalClosure); err == nil {
						t.Fatal("failed terminal encoder reported success")
					}
					_, credit := plainsocket.Ownership(c)
					if want := 512 + len(`{"label":"first"}`); credit != want {
						t.Fatalf("failed final retained %d bytes, want %d", credit, want)
					}
					expectFrames(t, p, 1011, "first")
				case "discard":
					if err := c.Close(plain.NormalClosure, ""); err != nil {
						t.Fatal(err)
					}
					expectFrames(t, p, 1000, "first")
				case "expiry":
					if err := c.ExpireAfter(time.Second, HeldDTO{"expiry"}, 4999); err != nil {
						t.Fatal(err)
					}
					time.Sleep(time.Second)
					expectFrames(t, p, 4999, "first", "second", "expiry")
				case "zero expiry", "negative expiry":
					var after time.Duration
					if event == "negative expiry" {
						after = -time.Second
					}
					if err := c.ExpireAfter(after, HeldDTO{"expiry"}, 4999); !errors.Is(err, fault.Closed) {
						t.Fatal("immediate expiry", err)
					}
					if err := c.ExpireAfter(time.Minute, HeldDTO{"late"}, 4001); !errors.Is(err, fault.Closed) {
						t.Fatal("expiry on closed socket", err)
					}
					expectFrames(t, p, 4999, "first", "second")
				case "error", "panic", "Goexit":
					close(end)
					synctest.Wait()
					expectFrames(t, p, 1011, "first")
				case "open return":
					close(end)
					expectFrames(t, p, 1000, "first", "second")
				case "drain":
					host.Stop()
					expectFrames(t, p, 1001, "first", "second")
				}
			})
		})
	}
}

func TestExpiryUsesElapsedTimeWithFrozenApplicationClock(t *testing.T) {
	const lifetime = 500 * time.Millisecond
	const maxWait = lifetime + 5*time.Second
	synctest.Test(t, func(t *testing.T) {
		appClock := testkit.NewClock(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC))
		expires := appClock.Now().Add(lifetime)
		_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })

		type frameRead struct {
			data []byte
			err  error
			at   time.Time
		}
		frameCtx, cancelFrame := context.WithTimeout(t.Context(), maxWait)
		defer cancelFrame()
		reading := make(chan struct{})
		frame := make(chan frameRead, 1)
		go func() {
			close(reading)
			data, err := p.ReadText(frameCtx)
			frame <- frameRead{data, err, time.Now()}
		}()
		<-reading
		after := expires.Sub(appClock.Now())
		started := time.Now()
		if err := c.ExpireAfter(after, HeldDTO{"expired"}, 4001); err != nil {
			t.Fatal(err)
		}
		read := <-frame
		cancelFrame()
		var got HeldDTO
		if read.err != nil || json.Unmarshal(read.data, &got) != nil || got.Label != "expired" {
			t.Fatalf("expected expired frame, got %s (%v)", read.data, read.err)
		}
		if elapsed := read.at.Sub(started); elapsed < lifetime || elapsed > maxWait {
			t.Fatalf("expiry after %v, want between %v and %v", elapsed, lifetime, maxWait)
		}
		closeCtx, cancelClose := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancelClose()
		_, err := p.ReadText(closeCtx)
		if code := hostkit.CloseStatus(err); code != 4001 {
			t.Fatalf("close %d, want 4001 (%v)", code, err)
		}
	})
}

func TestDeadlinePreparationOwnsPermitAndCredit(t *testing.T) {
	for _, winner := range []string{"shorter", "expiry", "final"} {
		t.Run(winner, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
				gate := &barrier{make(chan struct{}), make(chan struct{})}
				encoderBarriers.Store("slow", gate)
				defer encoderBarriers.Delete("slow")
				release := sync.OnceFunc(func() { close(gate.release) })
				defer release()
				until := time.Now().Add(time.Second)
				res := make(chan error, 1)
				go func() { res <- c.ExpireAfter(time.Until(until), HeldDTO{"slow"}, plain.PolicyViolation) }()
				<-gate.entered
				if err := c.ExpireAfter(time.Until(until), HeldDTO{"equal"}, plain.PolicyViolation); !errors.Is(err, fault.Overloaded) {
					t.Fatal("unfinished equal deadline", err)
				}
				switch winner {
				case "shorter":
					if err := c.ExpireAfter(time.Until(until.Add(-time.Millisecond)), HeldDTO{"shorter"}, plain.PolicyViolation); !errors.Is(err, fault.Overloaded) {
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
				if owners, credit := plainsocket.Ownership(c); owners != 1 || credit != 1024 {
					t.Fatalf("lost superseded encoder: %d owners, %d credit", owners, credit)
				}
				release()
				if err := <-res; !errors.Is(err, fault.Closed) {
					t.Fatal("obsolete encoder published", err)
				}
				synctest.Wait()
				if owners, credit := plainsocket.Ownership(c); owners != 0 || credit != 0 {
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
		if owners, credit := plainsocket.Ownership(c); owners != 1 || credit != 1024 {
			t.Fatal("physical close released an active encoder", owners, credit)
		}
		release()
		if err := <-result; !errors.Is(err, fault.Closed) {
			t.Fatal("pending send published after seal", err)
		}
		<-host.Done()
		if owners, credit := plainsocket.Ownership(c); owners != 0 || credit != 0 {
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

func TestCompetingReadAndPostSealCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
		first := make(chan error, 1)
		go func() {
			v, err := c.Read()
			if err == nil && v.Label != "one" {
				err = errors.New("first reader lost the frame")
			}
			first <- err
		}()
		synctest.Wait()
		if _, err := c.Read(); !errors.Is(err, fault.Overloaded) {
			t.Fatal("competing reader acquired the slot", err)
		}
		if err := p.SendText(t.Context(), []byte(`{"label":"one"}`)); err != nil {
			t.Fatal(err)
		}
		if err := <-first; err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.Send(ctx, HeldDTO{}); !errors.Is(err, context.Canceled) {
			t.Fatal("open socket lost caller cancellation", err)
		}
		if err := c.Close(plain.NormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		if err := c.Send(ctx, HeldDTO{}); !errors.Is(err, fault.Closed) {
			t.Fatal("cancellation masked sealed state", err)
		}
		expectFrames(t, p, 1000)
	})
}

func guestAdmission() h.PlainAdmission[h.NoQuery, h.NoQuery] {
	return h.PlainAdmission[h.NoQuery, h.NoQuery]{Headers: h.EmptyQuery(), Admit: func(context.Context, h.NoQuery) (h.NoQuery, error) { return h.NoQuery{}, nil }}
}

func TestDeadlineExtensionKeepsInstalledPairUntilPublication(t *testing.T) {
	for _, event := range []string{"published", "old expires", "invalid", "internal", "explicit close", "drain", "shortening"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
				old := time.Now().Add(time.Second)
				if err := c.ExpireAfter(time.Until(old), HeldDTO{"old"}, 4001); err != nil {
					t.Fatal(err)
				}
				next := old.Add(time.Second)
				switch event {
				case "invalid":
					if err := c.ExpireAfter(time.Until(next), HeldDTO{strings.Repeat("x", 513)}, 4002); err == nil {
						t.Fatal("invalid extension admitted")
					}
					time.Sleep(time.Second)
					expectFrames(t, p, 4001, "old")
					return
				case "internal":
					if err := c.ExpireAfter(time.Until(next), HeldDTO{"exit"}, 4002); err == nil {
						t.Fatal("failed extension admitted")
					}
					expectFrames(t, p, 1011)
					return
				}
				block := &barrier{make(chan struct{}), make(chan struct{})}
				encoderBarriers.Store("new", block)
				defer encoderBarriers.Delete("new")
				release := sync.OnceFunc(func() { close(block.release) })
				defer release()
				done := make(chan error, 1)
				go func() { done <- c.ExpireAfter(time.Until(next), HeldDTO{"new"}, 4002) }()
				<-block.entered
				if err := c.ExpireAfter(time.Until(old), HeldDTO{"equal"}, 4004); err != nil {
					t.Fatal("installed equal deadline failed", err)
				}
				if err := c.ExpireAfter(time.Until(next.Add(time.Second)), HeldDTO{"other"}, 4005); !errors.Is(err, fault.Overloaded) {
					t.Fatal("competing extension", err)
				}
				switch event {
				case "published":
					release()
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					time.Sleep(2 * time.Second)
					expectFrames(t, p, 4002, "new")
					return
				case "old expires":
					time.Sleep(time.Second)
					expectFrames(t, p, 4001, "old")
				case "explicit close":
					if err := c.CloseWith(HeldDTO{"explicit"}, 4003); err != nil {
						t.Fatal(err)
					}
					expectFrames(t, p, 4003, "explicit")
				case "drain":
					host.Stop()
					expectFrames(t, p, 1001)
				case "shortening":
					if err := c.ExpireAfter(time.Until(old.Add(-time.Millisecond)), HeldDTO{"short"}, 4008); !errors.Is(err, fault.Overloaded) {
						t.Fatal(err)
					}
					expectFrames(t, p, 1008)
				}
				if owners, credit := plainsocket.Ownership(c); owners != 1 || credit != 1024 {
					t.Fatal("obsolete encoder lost ownership", owners, credit)
				}
				release()
				if err := <-done; !errors.Is(err, fault.Closed) {
					t.Fatal("obsolete extension published", err)
				}
			})
		})
	}
}

func TestInvalidNewCutoffAndStaleExtensionFailure(t *testing.T) {
	for _, mode := range []string{"invalid first", "invalid shortening", "prompt close"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, p, c := terminalHost(t, func(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil })
				if mode != "invalid first" {
					if err := c.ExpireAfter(time.Minute, HeldDTO{"old"}, 4001); err != nil {
						t.Fatal(err)
					}
				}
				if mode != "prompt close" {
					if err := c.ExpireAfter(time.Second, HeldDTO{strings.Repeat("x", 513)}, 4002); err == nil {
						t.Fatal("accepted invalid expiry final")
					}
					expectFrames(t, p, 1011)
					return
				}
				gate := &barrier{make(chan struct{}), make(chan struct{})}
				encoderBarriers.Store("obsolete", gate)
				defer encoderBarriers.Delete("obsolete")
				release := sync.OnceFunc(func() { close(gate.release) })
				defer release()
				done := make(chan error, 1)
				go func() { done <- c.ExpireAfter(2*time.Minute, HeldDTO{"obsolete"}, 4002) }()
				<-gate.entered
				if err := c.Close(4003, "retired"); err != nil {
					t.Fatal(err)
				}
				expectFrames(t, p, 4003)
				release()
				if err := <-done; !errors.Is(err, fault.Closed) {
					t.Fatal("late codec failure replaced winning close", err)
				}
			})
		})
	}
}

func TestDeadlinePreparationHoldsOneLastMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.MaxMessageBytes, limits.MaxTerminalBytes = 512, 64
		_, p, c := limitedHost(t, limits, untilClosed)
		gate := &barrier{make(chan struct{}), make(chan struct{})}
		encoderBarriers.Store("new", gate)
		defer encoderBarriers.Delete("new")
		result := make(chan error, 1)
		go func() { result <- c.ExpireAfter(time.Second, HeldDTO{"new"}, 4001) }()
		<-gate.entered
		if _, credit := plainsocket.Ownership(c); credit != 2*limits.MaxTerminalBytes {
			t.Error("credit during the preparation", credit)
		}
		close(gate.release)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if _, credit := plainsocket.Ownership(c); credit != limits.MaxTerminalBytes {
			t.Error("credit of an idle connection", credit)
		}
		encoderBarriers.Delete("new")
		expectFrames(t, p, 4001, "new")
	})
}

// The reservation of a connection pays for its last message only, so a larger one is refused like other oversized output.
func TestLastMessageStaysWithinMaxTerminalBytes(t *testing.T) {
	fits, tooLarge := HeldDTO{strings.Repeat("x", 40)}, HeldDTO{strings.Repeat("x", 80)}
	limits := plain.DefaultLimits()
	limits.MaxMessageBytes, limits.MaxTerminalBytes = 512, 64
	for name, test := range map[string]struct {
		end  func(terminalSocket) error
		want []string
		code int
		err  bool
	}{
		"final":            {func(c terminalSocket) error { return c.CloseWith(fits, plain.PolicyViolation) }, []string{fits.Label}, 1008, false},
		"too large final":  {func(c terminalSocket) error { return c.CloseWith(tooLarge, plain.PolicyViolation) }, nil, 1011, true},
		"expiry":           {func(c terminalSocket) error { return c.ExpireAfter(time.Second, fits, 4001) }, []string{fits.Label}, 4001, false},
		"too large expiry": {func(c terminalSocket) error { return c.ExpireAfter(time.Second, tooLarge, 4001) }, nil, 1011, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, p, c := limitedHost(t, limits, untilClosed)
				if err := c.Send(t.Context(), tooLarge); err != nil {
					t.Fatal("an ordinary message has the limit of MaxMessageBytes", err)
				}
				var got HeldDTO
				if data, err := p.ReadText(t.Context()); err != nil || json.Unmarshal(data, &got) != nil || got != tooLarge {
					t.Fatal("ordinary message", got, err)
				}
				if err := test.end(c); (err != nil) != test.err {
					t.Fatal("last message", err)
				}
				expectFrames(t, p, test.code, test.want...)
			})
		})
	}
}
