package plainsocket

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	ws "github.com/coder/websocket"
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
		err := p.assemble(payload, 0)
		if err == nil || payload.reads != 0 || len(p.input) != 0 || p.inCount != 0 {
			t.Fatal("exhausted assembly read or queued payload", payload.reads, err)
		}
		if p.closeCode != ws.StatusTryAgainLater || p.class != capacityExceeded {
			t.Fatal("exhausted assembly missed the 1013 capacity refusal")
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
