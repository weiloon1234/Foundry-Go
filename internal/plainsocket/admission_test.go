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

func startProvisional(t *testing.T, endpoint *Endpoint) *Peer {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { server.Close(); client.Close() })
	p := endpoint.Reserve(t.Context(), netip.MustParseAddr("192.0.2.1"), server)
	if p == nil || !p.Commit(t.Context(), func() bool { return true }) || !p.Start(t.Context(), context.Background(), nil) {
		t.Fatal("failed to start provisional peer")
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
		p := startProvisional(t, e)
		startProvisional(t, e) // Terminal reservations occupy the endpoint's entire pool.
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

func TestLateMarkChecksAbsoluteProofDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limits := plain.DefaultLimits()
		p := startProvisional(t, NewListener().Endpoint(limits))
		// Delay timer delivery so only the public operation can enforce the cutoff.
		p.proofTimer.stop()
		time.Sleep(limits.ProofTimeout)
		c := connection[string, string]{peer: p}
		if err := c.MarkAuthenticated(); !errors.Is(err, fault.Closed) || p.class != proofTimeout || p.provisional.Active() != 1 {
			t.Fatal("late mark failed to preserve provisional ownership", err)
		}
	})
}
