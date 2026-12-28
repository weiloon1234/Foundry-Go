package plainsocket

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type emptyPayload struct{ reads int }

func (p *emptyPayload) Read([]byte) (int, error) {
	p.reads++
	return 0, io.EOF
}

func startPeer(t *testing.T, endpoint *Endpoint) *Peer {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { server.Close(); client.Close() })
	p := endpoint.Reserve(t.Context(), netip.MustParseAddr("192.0.2.1"), server)
	if p == nil || !p.Commit(t.Context(), func() bool { return true }) || !p.Start(t.Context(), context.Background(), nil) {
		t.Fatal("failed to start peer")
	}
	t.Cleanup(func() {
		p.work.Wait()
		p.Release()
	})
	return p
}

func TestZeroByteCreditRefusesBeforeReadingPayload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.MaxQueuedBytes = 2 * limits.MaxMessageBytes
		limits.MaxTotalQueuedBytes = limits.MaxQueuedBytes
		e := NewListener().Endpoint(limits)
		p := startPeer(t, e)
		startPeer(t, e) // Terminal reservations occupy the endpoint's entire pool.
		p.inCount++
		p.beginAssembly(time.Now().Add(limits.AssemblyTimeout))
		payload := &emptyPayload{}
		err := p.assemble(payload)
		if err == nil || payload.reads != 0 || len(p.input) != 0 || p.inCount != 0 {
			t.Fatal("exhausted assembly read or queued payload", payload.reads, err)
		}
		if p.closeCode != ws.StatusTryAgainLater || p.class != capacityExceeded {
			t.Fatal("exhausted assembly missed the 1013 capacity refusal")
		}
	})
}

// readerFunc calls itself for each part of a message, while the peer waits for that part.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(b []byte) (int, error) { return f(b) }

// With Backpressure an arriving message keeps the room that it may need of its own connection, so no Send takes it
// midway. It takes from the limits that all connections share only what arrived.
func TestArrivingMessageKeepsTheRoomOfItsConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.Backpressure, limits.SendBackpressure = true, true
		limits.InboundQueue, limits.MaxMessageBytes, limits.MaxTerminalBytes = 1, 16<<10, 12<<10
		limits.MaxQueuedBytes = 3 * limits.MaxMessageBytes
		e := NewListener().Endpoint(limits)
		p := startPeer(t, e)
		c := &connection[string, string]{peer: p, out: contract.StringJSON[string](), codecLimits: JSONLimits(limits.MaxMessageBytes)}
		idle, arrived, sent := p.charge, 0, make(chan error, 1)
		p.inCount++
		p.beginAssembly(time.Now().Add(limits.AssemblyTimeout))
		p.promised = limits.MaxMessageBytes
		err := p.assemble(readerFunc(func(b []byte) (int, error) {
			e.listener.mu.Lock()
			if room := limits.MaxQueuedBytes - idle - limits.MaxMessageBytes; p.available() != room {
				t.Errorf("after %d bytes others may take %d of the connection, want %d", arrived, p.available(), room)
			}
			if e.bytes != idle+arrived+len(b) {
				t.Errorf("after %d bytes the endpoint counts %d", arrived, e.bytes-idle)
			}
			e.listener.mu.Unlock()
			if arrived == 0 {
				e.listener.mu.Lock()
				p.take(TerminalBytes(limits)) // As ExpireAfter does while it encodes its message.
				e.listener.mu.Unlock()
				go func() { sent <- c.Send(t.Context(), "message") }()
				synctest.Wait()
				select {
				case err := <-sent:
					t.Error("Send did not wait for the arriving message: ", err)
				default:
				}
				e.listener.mu.Lock()
				p.refund(TerminalBytes(limits))
				e.listener.mu.Unlock()
				if err := <-sent; err != nil {
					t.Error(err)
				}
				e.listener.mu.Lock()
				p.discardOutput()
				e.listener.mu.Unlock()
			}
			if arrived >= 300 {
				return 0, io.EOF
			}
			arrived += 100
			return copy(b, strings.Repeat("x", 100)), nil
		}))
		if err != nil || len(p.input) != 1 || p.promised != 0 || p.charge != idle+arrived {
			t.Fatal("the message left credit behind", err, len(p.input), p.promised, p.charge-idle)
		}
	})
}

// A Send that waited for the shared credit could wait for another connection that waits as well.
func TestSendBackpressureDoesNotWaitForSharedCredit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		limits.SendBackpressure = true
		e := NewListener().Endpoint(limits)
		c := &connection[string, string]{peer: startPeer(t, e)}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		for name, used := range map[string]*int{"endpoint": &e.bytes, "listener": &e.listener.bytes} {
			before := *used
			*used = 256 << 20
			if err := c.Send(ctx, "message"); !errors.Is(err, fault.Overloaded) {
				t.Errorf("Send with the byte limit of the %s used up: %v", name, err)
			}
			*used = before
		}
	})
}

type pastDeadline struct{ context.Context }

func (pastDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestReserveChecksAbsoluteDeadlineBeforeAcquisition(t *testing.T) {
	l := NewListener()
	e := l.Endpoint(plain.DefaultLimits())
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	if p := e.Reserve(pastDeadline{t.Context()}, netip.MustParseAddr("192.0.2.8"), server); p != nil || len(e.ips) != 0 || e.total.Active() != 0 || l.bytes != 0 || len(l.peers) != 0 {
		t.Fatal("expired request acquired socket resources")
	}
}

// A subscriber usually owns a whole /64 and could take every slot with one address after the other.
func TestReserveCountsAnIPv6SubscriberOnce(t *testing.T) {
	limits := plain.DefaultLimits()
	limits.MaxConnectionsPerIP = 1
	e := NewListener().Endpoint(limits)
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	var admitted []*Peer
	for _, step := range []struct {
		address string
		want    bool
	}{{"2001:db8:1:2::1", true}, {"2001:db8:1:2::2", false}, {"2001:db8:1:3::1", true}, {"192.0.2.8", true}, {"192.0.2.9", true}, {"::ffff:192.0.2.9", false}} {
		p := e.Reserve(t.Context(), netip.MustParseAddr(step.address), server)
		if (p != nil) != step.want {
			t.Errorf("%s admitted: %t", step.address, p != nil)
		}
		if p != nil {
			admitted = append(admitted, p)
		}
	}
	for _, p := range admitted {
		p.Release()
	}
	if len(e.ips) != 0 {
		t.Fatal("a released connection still counts")
	}
}

// Each connection used to reserve MaxMessageBytes, so an endpoint for large results was full at 256 idle devices.
func TestTerminalReservationLeavesRoomForAFleet(t *testing.T) {
	limits := plain.DefaultLimits()
	limits.MaxMessageBytes, limits.MaxTerminalBytes = 1<<20, 16<<10
	limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 8<<20, 256<<20
	limits.MaxConnections, limits.MaxConnectionsPerIP = 1024, 1024
	if err := limits.Validate(); err != nil {
		t.Fatal(err)
	}
	l := NewListener()
	e := l.Endpoint(limits)
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	admitted := make([]*Peer, 0, limits.MaxConnections)
	for range limits.MaxConnections {
		p := e.Reserve(t.Context(), netip.MustParseAddr("192.0.2.1"), server)
		if p == nil {
			t.Fatal("the byte budget refused a connection", len(admitted))
		}
		admitted = append(admitted, p)
	}
	if last := admitted[len(admitted)-1]; l.bytes != limits.MaxConnections*limits.MaxTerminalBytes || !last.take(limits.MaxMessageBytes) {
		t.Fatal("a full endpoint has no room for one message", l.bytes)
	}
	for _, p := range admitted {
		p.Release()
	}
	if l.bytes != 0 || e.bytes != 0 {
		t.Fatal("released connections keep credit", l.bytes, e.bytes)
	}
}

func TestMaxTerminalBytesIsAtMostOneMessage(t *testing.T) {
	for value, valid := range map[int]bool{-1: false, 0: true, 1: true, 64 << 10: true, 64<<10 + 1: false} {
		limits := plain.DefaultLimits()
		limits.MaxTerminalBytes = value
		if err := limits.Validate(); (err == nil) != valid || err != nil && !errors.Is(err, fault.Invalid) {
			t.Errorf("MaxTerminalBytes %d: %v", value, err)
		}
	}
	limits := plain.DefaultLimits()
	if got := TerminalBytes(limits); got != limits.MaxMessageBytes {
		t.Error("an unset MaxTerminalBytes reserves", got)
	}
}
