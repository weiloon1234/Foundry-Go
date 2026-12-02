package plainsocket

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/tokenbucket"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

// Listener serializes admission, accounting, handoff and terminal decisions
// for the declarations on this prepared HTTP instance.
type Listener struct {
	mu       sync.Mutex
	peers    map[*Peer]struct{}
	deadline time.Time
	bytes    int
	closes   [closeClasses]uint64
	refusals [refusalClasses]uint64
}

func NewListener() *Listener { return &Listener{peers: make(map[*Peer]struct{})} }

type Endpoint struct {
	listener           *Listener
	limits             plain.Limits
	total, provisional *admission.Semaphore
	ips                map[netip.Addr]int
	bytes              int
}

func (l *Listener) Endpoint(limits plain.Limits) *Endpoint {
	return &Endpoint{listener: l, limits: limits, total: admission.New(limits.MaxConnections),
		provisional: admission.New(limits.MaxUnauthenticated), ips: make(map[netip.Addr]int)}
}

type Peer struct {
	*Endpoint
	ip                                        netip.Addr
	physical                                  net.Conn
	work                                      sync.WaitGroup
	started, committed, authenticated, sealed bool
	wireDone                                  bool
	handoffDone                               bool
	bucket                                    tokenbucket.Bucket
	lastMessage                               time.Time
	assembling                                *ownedTimer
	assemblyUntil                             time.Time
	charge, retained                          int
	class                                     closeClass
	domain                                    context.Context
	cancel                                    context.CancelFunc
	wire                                      *ws.Conn
	proofAt, expires, cutoff                  time.Time
	proofTimer, expiryTimer, closeTimer       *ownedTimer
	closeCode                                 ws.StatusCode
	reason                                    string
	terminal                                  []byte
	preparingFinal                            bool
	deadlineGeneration                        uint64
	preparingExpiry                           bool
	expiryFinal                               []byte
	input, output                             [][]byte
	inCount, outCount                         int
	reading, encoding                         bool
	readable, writable                        chan struct{}
}

func (e *Endpoint) Reserve(ctx context.Context, ip netip.Addr, physical net.Conn) *Peer {
	l := e.listener
	l.mu.Lock()
	defer l.mu.Unlock()
	if physical == nil || !ip.IsValid() || ctx.Err() != nil || !l.deadline.IsZero() {
		l.refusals[Unavailable]++
		return nil
	}
	if e.ips[ip] >= e.limits.MaxConnectionsPerIP || !e.total.TryAcquire() {
		l.refusals[Capacity]++
		return nil
	}
	if !e.provisional.TryAcquire() {
		l.refusals[Capacity]++
		e.total.Release()
		return nil
	}
	p := &Peer{Endpoint: e, ip: ip, physical: physical, readable: make(chan struct{}, 1), writable: make(chan struct{}, 1)}
	if !p.take(e.limits.MaxMessageBytes) {
		l.refusals[Capacity]++
		e.total.Release()
		e.provisional.Release()
		return nil
	}
	e.ips[ip]++
	l.peers[p] = struct{}{}
	return p
}

// Release follows the synchronous handoff or Serve, which joins the handler,
// wire loops, timers and admitted public calls.
func (p *Peer) Release() {
	l := p.listener
	l.mu.Lock()
	defer l.mu.Unlock()
	if !p.started {
		p.handoffDone = true
		p.closeTimer.stop()
		l.mu.Unlock()
		p.work.Wait()
		l.mu.Lock()
	}
	if p.started {
		l.closes[p.class]++
	}
	delete(l.peers, p)
	// Escaped handles can outlive this listener. Drop payloads and transport
	// dependencies once all workers have exited, including after a failed flush.
	p.input, p.output, p.terminal, p.expiryFinal = nil, nil, nil, nil
	p.wire, p.physical, p.domain, p.cancel = nil, nil, nil, nil
	p.refund(p.charge)
	p.ips[p.ip]--
	if p.ips[p.ip] == 0 {
		delete(p.ips, p.ip)
	}
	if !p.authenticated {
		p.provisional.Release()
	}
	p.total.Release()
}

func (p *Peer) available() int {
	return min(p.limits.MaxQueuedBytes-p.charge, p.limits.MaxTotalQueuedBytes-p.Endpoint.bytes, (256<<20)-p.listener.bytes)
}

func (p *Peer) take(n int) bool {
	if n > p.available() {
		return false
	}
	p.charge += n
	p.Endpoint.bytes += n
	p.listener.bytes += n
	return true
}

func (p *Peer) refund(n int) {
	p.charge -= n
	p.Endpoint.bytes -= n
	p.listener.bytes -= n
}

func (p *Peer) releaseData(data []byte) {
	p.retained -= len(data)
	p.refund(len(data))
}

type ownedTimer struct {
	timer *time.Timer
	work  *sync.WaitGroup
}

func (p *Peer) after(at time.Time, f func()) *ownedTimer {
	p.work.Add(1)
	return &ownedTimer{time.AfterFunc(time.Until(at), func() { defer p.work.Done(); f() }), &p.work}
}

func (t *ownedTimer) stop() {
	if t != nil && t.timer.Stop() {
		t.work.Done()
	}
}

// Commit decides whether the handshake may send 101 before any native I/O.
func (p *Peer) Commit(ctx context.Context, admitted func() bool) bool {
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	if ctx.Err() != nil || !p.listener.deadline.IsZero() || !admitted() {
		return false
	}
	if at, ok := ctx.Deadline(); ok && !time.Now().Before(at) {
		return false
	}
	p.committed = true
	return true
}

func (p *Peer) Start(ctx, domain context.Context, wire *ws.Conn) bool {
	l := p.listener
	l.mu.Lock()
	defer l.mu.Unlock()
	if !p.committed || !l.deadline.IsZero() || ctx.Err() != nil {
		return false
	}
	if at, ok := ctx.Deadline(); ok && !time.Now().Before(at) {
		return false
	}
	p.domain, p.cancel = context.WithCancel(domain)
	p.wire = wire
	p.started = true
	p.bucket = tokenbucket.Full(p.limits.MessagesPerSecond)
	p.lastMessage = time.Now()
	p.proofAt = time.Now().Add(p.limits.ProofTimeout)
	p.proofTimer = p.after(p.proofAt, func() { l.mu.Lock(); defer l.mu.Unlock(); p.checkDeadline() })
	return true
}

func (l *Listener) Drain(at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.deadline.IsZero() && !at.Before(l.deadline) {
		return
	}
	l.deadline = at
	for p := range l.peers {
		if !p.started {
			// Pending handoffs have no domain worker. Closing the held physical
			// transport interrupts a stalled handoff even before hijack returns.
			if !p.handoffDone {
				cutoff := time.Now().Add(p.limits.CloseTimeout)
				if at.Before(cutoff) {
					cutoff = at
				}
				p.armCutoff(cutoff)
			}
			continue
		}
		p.seal(draining, ws.StatusGoingAway, "", true)
		p.armCutoff(at)
	}
}

func (p *Peer) armCutoff(at time.Time) {
	if p.wireDone || (!p.cutoff.IsZero() && !at.Before(p.cutoff)) {
		return
	}
	p.closeTimer.stop()
	p.cutoff = at
	p.closeTimer = p.after(at, func() { _ = p.physical.Close() })
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (p *Peer) seal(class closeClass, code ws.StatusCode, reason string, flush bool) bool {
	if p.sealed {
		return false
	}
	p.sealed, p.class = true, class
	p.closeCode, p.reason = code, reason
	p.cancel()
	p.endAssembly()
	p.armCutoff(time.Now().Add(p.limits.CloseTimeout))
	p.proofTimer.stop()
	p.expiryTimer.stop()
	for _, data := range p.input {
		p.inCount--
		p.releaseData(data)
	}
	p.input = nil
	if !flush {
		p.discardOutput()
	}
	p.expiryFinal = nil
	notify(p.writable)
	return true
}

func (p *Peer) discardOutput() {
	for _, data := range p.output {
		p.outCount--
		p.releaseData(data)
	}
	p.output = nil
}

func (p *Peer) checkDeadline() {
	now := time.Now()
	if !p.authenticated && !now.Before(p.proofAt) {
		p.seal(proofTimeout, ws.StatusPolicyViolation, "", false)
	} else if !p.expires.IsZero() && !now.Before(p.expires) {
		final := p.expiryFinal
		if p.seal(sessionExpiry, ws.StatusPolicyViolation, "", true) {
			p.terminal = final
		}
	}
}
