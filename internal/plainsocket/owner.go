package plainsocket

import (
	"cmp"
	"context"
	"net"
	"net/netip"
	"sync"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/clientnetwork"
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

// maxListenerBytes bounds the reserved and retained bytes of all endpoints together.
const maxListenerBytes = 256 << 20

// TerminalBytes is the reservation of one open connection for its last message.
func TerminalBytes(limits plain.Limits) int {
	return cmp.Or(limits.MaxTerminalBytes, limits.MaxMessageBytes)
}

// Fit is the number of idle connections that a byte budget holds beside one ordinary message.
func Fit(limits plain.Limits, budget int) int {
	return max(0, min(budget, maxListenerBytes)-limits.MaxMessageBytes) / TerminalBytes(limits)
}

// Crowded reports whether the idle connections of all endpoints together, each at its MaxConnections or at the end
// of its own budget, leave no room for an ordinary message within the budget of the listener.
func Crowded(endpoints []plain.Limits) bool {
	reserved, message := int64(0), 0
	for _, limits := range endpoints {
		reserved += min(int64(limits.MaxConnections)*int64(TerminalBytes(limits)), int64(limits.MaxTotalQueuedBytes))
		message = max(message, limits.MaxMessageBytes)
	}
	return reserved > int64(maxListenerBytes-message)
}

type Endpoint struct {
	listener *Listener
	limits   plain.Limits
	total    *admission.Semaphore
	// ips counts connections by clientnetwork.Of.
	ips   map[netip.Addr]int
	bytes int
}

func (l *Listener) Endpoint(limits plain.Limits) *Endpoint {
	return &Endpoint{listener: l, limits: limits, total: admission.New(limits.MaxConnections),
		ips: make(map[netip.Addr]int)}
}

type Peer struct {
	*Endpoint
	ip                         netip.Addr
	physical                   net.Conn
	work                       sync.WaitGroup
	started, committed, sealed bool
	wireDone                   bool
	handoffDone                bool
	bucket                     tokenbucket.Bucket
	lastMessage                time.Time
	assembling                 *ownedTimer
	assemblyUntil              time.Time
	charge, retained           int
	// promised is what an arriving message may still use of the connection's own credit, with Backpressure.
	// The shared limits count what arrived and the next read of at most 4 KiB: a peer that starts a message and
	// never finishes it must not use them up with a few bytes.
	promised                int
	class                   closeClass
	domain                  context.Context
	cancel                  context.CancelFunc
	wire                    *ws.Conn
	expires, cutoff         time.Time
	expiryTimer, closeTimer *ownedTimer
	closeCode               ws.StatusCode
	reason                  string
	terminal                []byte
	preparingFinal          bool
	deadlineGeneration      uint64
	preparingExpiry         bool
	expiryCode              ws.StatusCode
	expiryFinal             []byte
	input, output           [][]byte
	inCount, outCount       int
	stopDecode              context.CancelFunc
	reading, encoding       bool
	readable, writable      chan struct{}
	// resumed wakes input paused by Backpressure. lastInput is the latest
	// progress of the reader, which the heartbeat accepts as a live peer.
	resumed   chan struct{}
	paused    bool
	lastInput time.Time
	// sending holds the Send that SendBackpressure serves; the runtime wakes the others in the
	// order they came. room wakes that one Send when bytes or a queue slot became free.
	sending, room chan struct{}
}

func requestExpired(ctx context.Context) bool {
	at, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && !time.Now().Before(at)
}

func (e *Endpoint) Reserve(ctx context.Context, ip netip.Addr, physical net.Conn) *Peer {
	l := e.listener
	l.mu.Lock()
	defer l.mu.Unlock()
	if physical == nil || !ip.IsValid() || requestExpired(ctx) || !l.deadline.IsZero() {
		l.refusals[Unavailable]++
		return nil
	}
	ip = clientnetwork.Of(ip)
	if e.ips[ip] >= e.limits.MaxConnectionsPerIP || !e.total.TryAcquire() {
		l.refusals[Capacity]++
		return nil
	}
	p := &Peer{Endpoint: e, ip: ip, physical: physical, readable: make(chan struct{}, 1), writable: make(chan struct{}, 1), resumed: make(chan struct{}, 1), sending: make(chan struct{}, 1), room: make(chan struct{}, 1)}
	if !p.take(TerminalBytes(e.limits)) {
		l.refusals[Capacity]++
		e.total.Release()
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
	p.total.Release()
}

func (p *Peer) available() int {
	return min(p.limits.MaxQueuedBytes-p.charge-p.promised, p.shared())
}

// shared is the credit that all connections of the endpoint and of the listener have left.
func (p *Peer) shared() int {
	return min(p.limits.MaxTotalQueuedBytes-p.Endpoint.bytes, maxListenerBytes-p.listener.bytes)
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
	notify(p.resumed)
	notify(p.room)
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
	if requestExpired(ctx) || !p.listener.deadline.IsZero() || !admitted() {
		return false
	}
	p.committed = true
	return true
}

func (p *Peer) Start(ctx, domain context.Context, wire *ws.Conn) bool {
	l := p.listener
	l.mu.Lock()
	defer l.mu.Unlock()
	if !p.committed || !l.deadline.IsZero() || requestExpired(ctx) {
		return false
	}
	p.domain, p.cancel = context.WithCancel(domain)
	p.wire = wire
	p.started = true
	p.bucket = tokenbucket.Full(p.limits.MessagesPerSecond)
	p.lastMessage = time.Now()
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
		if !p.seal(draining, ws.StatusGoingAway, "", true) {
			// Shutdown also ends the input a peer's close frame left readable.
			p.endInput()
		}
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
	p.expiryTimer.stop()
	// The messages before a peer's close frame arrived whole, so Read still
	// delivers them. Every other end drops them and stops a running decode.
	if class != peerClose {
		p.endInput()
	}
	if !flush {
		p.discardOutput()
	}
	p.expiryFinal = nil
	notify(p.writable)
	return true
}

// inputEnded reports whether received input may no longer be read. A peer's
// close frame keeps what arrived before it readable until the installed expiry
// or the server's shutdown.
func (p *Peer) inputEnded() bool {
	return p.sealed && (p.class != peerClose || !p.listener.deadline.IsZero() || !p.expires.IsZero() && !time.Now().Before(p.expires))
}

// endInput drops received messages and stops a running decode.
func (p *Peer) endInput() {
	p.discardInput()
	if p.stopDecode != nil {
		p.stopDecode()
	}
}

func (p *Peer) discardInput() {
	for _, data := range p.input {
		p.inCount--
		p.releaseData(data)
	}
	p.input = nil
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
	if !p.expires.IsZero() && !now.Before(p.expires) {
		final := p.expiryFinal
		if p.seal(sessionExpiry, p.expiryCode, "", true) {
			p.terminal = final
		}
	}
}
