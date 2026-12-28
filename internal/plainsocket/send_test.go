package plainsocket_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

// narrowLimits has one queue slot and credit for one outgoing message beside waiting input, so
// concurrent senders reach every limit.
func narrowLimits() plain.Limits {
	limits := plain.DefaultLimits()
	limits.SendBackpressure = true
	limits.InboundQueue, limits.OutboundQueue = 1, 1
	limits.MaxMessageBytes = 512
	limits.MaxQueuedBytes = 3 * limits.MaxMessageBytes
	return limits
}

func untilClosed(ctx context.Context, _ terminalSocket) error { <-ctx.Done(); return nil }

func TestSendBackpressureLosesNoMessageOfConcurrentSenders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const senders, messages = 8, 50
		host, p, c := limitedHost(t, narrowLimits(), untilClosed)
		failed := make(chan error, senders)
		for sender := range senders {
			go func() {
				for i := range messages {
					if err := c.Send(t.Context(), HeldDTO{fmt.Sprintf("%d.%d", sender, i)}); err != nil {
						failed <- err
						return
					}
				}
				failed <- nil
			}()
		}
		next := make([]int, senders)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for range senders * messages {
			data, err := p.ReadText(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got HeldDTO
			var sender, i int
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Sscanf(got.Label, "%d.%d", &sender, &i); err != nil || next[sender] != i {
				t.Fatal("a sender's messages changed their order", got.Label, next)
			}
			next[sender]++
		}
		for range senders {
			if err := <-failed; err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Close(plain.NormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		host.Stop()
		<-host.Done()
		if owners, bytes := plainsocket.Ownership(c); owners != 0 || bytes != 0 {
			t.Fatal("waiting senders leaked ownership", owners, bytes)
		}
	})
}

func TestWaitingSendsKeepTheirOrderAndTheirOwnContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := narrowLimits()
		limits.OutboundQueue, limits.MaxQueuedBytes = 4, 8*limits.MaxMessageBytes
		_, p, c := limitedHost(t, limits, untilClosed)
		block := &barrier{make(chan struct{}), make(chan struct{})}
		release := sync.OnceFunc(func() { close(block.release) })
		defer release()
		encoderBarriers.Store("new", block)
		defer encoderBarriers.Delete("new")
		results := make(map[string]chan error)
		send := func(ctx context.Context, label string) {
			result := make(chan error, 1)
			results[label] = result
			go func() { result <- c.Send(ctx, HeldDTO{label}) }()
			synctest.Wait()
		}
		send(t.Context(), "new")
		<-block.entered
		ctx, cancel := context.WithCancel(t.Context())
		send(t.Context(), "first")
		send(ctx, "given up")
		send(t.Context(), "second")
		send(t.Context(), "third")
		cancel()
		if err := <-results["given up"]; !errors.Is(err, context.Canceled) {
			t.Fatal("a waiting send ignored its context", err)
		}
		release()
		for _, label := range []string{"new", "first", "second", "third"} {
			if err := <-results[label]; err != nil {
				t.Fatal(label, err)
			}
		}
		if err := c.CloseWith(HeldDTO{"final"}, plain.NormalClosure); err != nil {
			t.Fatal(err)
		}
		expectFrames(t, p, 1000, "new", "first", "second", "third", "final")
	})
}

func TestWaitingSendEndsWithTheConnection(t *testing.T) {
	for _, test := range []struct {
		cause plain.CloseCause
		end   func(terminalSocket) error
	}{
		// The peer reads nothing: the write in progress runs into its timeout.
		{plain.TransportLost, func(terminalSocket) error { return nil }},
		{plain.ApplicationClosed, func(c terminalSocket) error { return c.Close(plain.NormalClosure, "") }},
		{plain.Expired, func(c terminalSocket) error { return c.ExpireAfter(time.Second, HeldDTO{"expired"}, 4000) }},
	} {
		t.Run(string(test.cause), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				limits := narrowLimits()
				limits.PingInterval = time.Minute
				host, _, c := limitedHost(t, limits, untilClosed)
				failed := make(chan error, 3)
				for range cap(failed) {
					go func() {
						for {
							if err := c.Send(context.Background(), HeldDTO{strings.Repeat("x", 400)}); err != nil {
								failed <- err
								return
							}
						}
					}()
				}
				synctest.Wait()
				started := time.Now()
				if err := test.end(c); err != nil {
					t.Fatal(err)
				}
				for range cap(failed) {
					err := <-failed
					var closed *plain.ClosedError
					if !errors.Is(err, fault.Closed) || !errors.As(err, &closed) || closed.Cause != test.cause {
						t.Errorf("a waiting send ended with %v (%v)", err, closed)
					}
				}
				if waited := time.Since(started); waited > limits.WriteTimeout {
					t.Error("the senders waited", waited)
				}
				host.Stop()
				<-host.Done()
				if owners, bytes := plainsocket.Ownership(c); owners != 0 || bytes != 0 {
					t.Error("waiting senders leaked ownership", owners, bytes)
				}
			})
		})
	}
}

// One goroutine reads and answers. Input that only it can read must never hold the credit that its
// Send waits for.
func TestSendBackpressureNeverWaitsForUnreadInput(t *testing.T) {
	for _, backpressure := range []bool{false, true} {
		t.Run(fmt.Sprintf("input backpressure %t", backpressure), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				limits := narrowLimits()
				limits.Backpressure = backpressure
				limits.MessagesPerSecond = 10_000
				const messages = 40
				_, p, _ := limitedHost(t, limits, func(ctx context.Context, c terminalSocket) error {
					for range messages {
						in, err := c.Read()
						if err != nil {
							return err
						}
						for range 3 {
							if err := c.Send(ctx, in); err != nil {
								return err
							}
						}
					}
					return nil
				})
				ask := func(times int) {
					for range times {
						if err := p.SendText(t.Context(), []byte(`{"label":"`+strings.Repeat("y", 490)+`"}`)); err != nil {
							t.Error(err)
						}
					}
				}
				// Without input backpressure a second waiting message would close the connection, so the
				// next one follows the first answer to the one before. It then waits during two sends.
				if backpressure {
					go ask(messages)
				} else {
					ask(1)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				for answer := range 3 * messages {
					if _, err := p.ReadText(ctx); err != nil {
						t.Fatal("after", answer, "answers:", err)
					}
					if !backpressure && answer%3 == 0 && answer/3 < messages-1 {
						ask(1)
					}
				}
			})
		})
	}
}

// Input that finds no credit closes the connection, or waits with input backpressure. A sender that fills its
// queue must therefore leave room for all of InboundQueue, also for slots that small messages hold just now.
func TestSendBackpressureLeavesRoomForInput(t *testing.T) {
	for _, backpressure := range []bool{false, true} {
		t.Run(fmt.Sprintf("input backpressure %t", backpressure), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				limits := narrowLimits()
				limits.Backpressure = backpressure
				limits.InboundQueue, limits.OutboundQueue, limits.MaxQueuedBytes = 2, 16, 7*limits.MaxMessageBytes
				full := HeldDTO{strings.Repeat("x", limits.MaxMessageBytes-len(`{"label":""}`))}
				turns, read := make(chan int, 2), 0
				defer close(turns)
				_, p, c := limitedHost(t, limits, func(_ context.Context, c terminalSocket) error {
					for messages := range turns {
						for range messages {
							if _, err := c.Read(); err != nil {
								return err
							}
							read++
						}
					}
					return nil
				})
				ask := func(input HeldDTO) {
					data, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					for range limits.InboundQueue {
						if err := p.SendText(t.Context(), data); err != nil {
							t.Fatal("the peer cannot send while output waits: ", err)
						}
					}
					synctest.Wait()
				}
				ask(HeldDTO{"small"})
				const messages = 20
				sent := make(chan error, 1)
				go func() {
					for range messages {
						if err := c.Send(context.Background(), full); err != nil {
							sent <- err
							return
						}
					}
					sent <- nil
				}()
				synctest.Wait() // The queue holds all that Send may put there, and the peer has read nothing.
				turns <- limits.InboundQueue
				synctest.Wait()
				if err := c.ExpireAfter(time.Hour, HeldDTO{"expired"}, 4000); err != nil {
					t.Fatal("waiting output left no room for the final message of an expiry: ", err)
				}
				ask(full)
				turns <- limits.InboundQueue
				synctest.Wait()
				if read != 2*limits.InboundQueue {
					t.Fatal("the input waits for the output, messages read: ", read)
				}
				for i := range messages {
					if data, err := p.ReadText(t.Context()); err != nil || len(data) != limits.MaxMessageBytes {
						t.Fatalf("message %d of %d bytes: %v", i, len(data), err)
					}
				}
				if err := <-sent; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// A waiting Send keeps the terminal reservation free, and no whole message when the last message is small.
func TestWaitingSendLeavesOnlyMaxTerminalBytesForTheLastMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := narrowLimits()
		limits.OutboundQueue, limits.MaxTerminalBytes = 16, 64
		limits.MaxQueuedBytes += limits.MaxTerminalBytes
		_, p, c := limitedHost(t, limits, untilClosed)
		send := func() error {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			defer synctest.Wait()
			return c.Send(ctx, HeldDTO{"message"})
		}
		// The first is being written to a peer that does not read. The second fits beside it, one input and the last message.
		if first, second := send(), send(); first != nil || second != nil {
			t.Fatal("a message that fits waits: ", first, second)
		}
		if err := send(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("a message took the room of the input or of the last message: ", err)
		}
		if err := c.CloseWith(HeldDTO{"final"}, plain.NormalClosure); err != nil {
			t.Fatal(err)
		}
		expectFrames(t, p, 1000, "message", "message", "final")
	})
}

func TestSendBackpressureNeedsRoomForInputAndOutput(t *testing.T) {
	limits := narrowLimits()
	if err := limits.Validate(); err != nil {
		t.Fatal(err)
	}
	limits.MaxQueuedBytes--
	if err := limits.Validate(); !errors.Is(err, fault.Invalid) {
		t.Fatal("accepted a budget in which a sender can wait for input that only it reads", err)
	}
}

func TestSendRefusesAtOnceWithoutBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := narrowLimits()
		limits.SendBackpressure = false
		_, _, c := limitedHost(t, limits, untilClosed)
		var errs []error
		for range 3 { // One is written, one waits in the queue.
			errs = append(errs, c.Send(t.Context(), HeldDTO{"message"}))
			synctest.Wait()
		}
		if !slices.ContainsFunc(errs, func(err error) bool { return errors.Is(err, fault.Overloaded) }) {
			t.Fatal("a full queue accepted another message", errs)
		}
	})
}
