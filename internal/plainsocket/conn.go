package plainsocket

import (
	"context"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type connection[In, Out any] struct {
	peer        *Peer
	in          contract.JSON[In]
	out         contract.JSON[Out]
	codecLimits contract.JSONLimits
	invalid     []byte
}

func Serve[In, Out any](p *Peer, in contract.JSON[In], out contract.JSON[Out], invalid []byte, handler func(context.Context, plain.Conn[In, Out]) error) {
	c := &connection[In, Out]{p, in, out, JSONLimits(p.limits.MaxMessageBytes), invalid}
	wireCtx, stop := context.WithCancel(context.WithoutCancel(p.domain))

	p.work.Go(func() { p.receive(wireCtx) })
	p.work.Go(func() { defer stop(); p.write(wireCtx) })
	p.work.Go(func() { p.heartbeat(wireCtx) })
	err := callback.Isolated("plain WebSocket handler", func() error { return handler(p.domain, c) })
	p.listener.mu.Lock()
	p.checkDeadline()
	if err != nil {
		p.seal(internalFailure, ws.StatusInternalError, "", false)
	} else {
		p.seal(normal, ws.StatusNormalClosure, "", true)
	}
	// Input the handler left behind has no reader.
	p.discardInput()
	p.listener.mu.Unlock()
	p.work.Wait()
}

// closed reports the end of a sealed connection. The caller holds the listener lock.
func (p *Peer) closed() error {
	return safeerror.WrapFault(fault.Closed, "plain WebSocket is closed", &plain.ClosedError{Cause: closeCauses[p.class]})
}
func busy() error {
	return safeerror.NewFault(fault.Overloaded, "plain WebSocket capacity is exhausted")
}

func (c *connection[In, Out]) Read() (In, error) {
	p := c.peer
	var zero In
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if p.inputEnded() || p.sealed && len(p.input) == 0 {
		defer l.mu.Unlock()
		return zero, p.closed()
	}
	if p.reading {
		l.mu.Unlock()
		return zero, busy()
	}
	p.reading = true
	p.work.Add(1)
	defer p.work.Done()
	defer func() { p.reading = false; l.mu.Unlock() }()
	for len(p.input) == 0 && !p.sealed {
		l.mu.Unlock()
		select {
		case <-p.domain.Done():
		case <-p.readable:
		}
		l.mu.Lock()
		p.checkDeadline()
	}
	if p.inputEnded() || len(p.input) == 0 {
		return zero, p.closed()
	}
	data := pop(&p.input)
	// A peer's close cancels the handler context but not the decoding of what
	// arrived before it, so seal stops this context for every other end.
	ctx, stop := context.WithCancel(context.WithoutCancel(p.domain))
	defer stop()
	p.stopDecode = stop
	l.mu.Unlock()
	value, err := c.in.Decode(ctx, data, c.codecLimits)
	l.mu.Lock()
	p.stopDecode = nil
	p.inCount--
	p.releaseData(data)
	p.checkDeadline()
	if p.inputEnded() {
		return zero, p.closed()
	}
	if err != nil {
		// A rejected message ends the input, also after the peer closed.
		p.discardInput()
		if safeerror.HasCode(err, fault.Internal) || safeerror.IsPanic(err) {
			p.seal(internalFailure, ws.StatusInternalError, "", false)
		} else if p.seal(descriptorRejected, ws.StatusInvalidFramePayloadData, "", true) {
			p.terminal = c.invalid
		}
		return zero, err
	}
	return value, nil
}

func pop(queue *[][]byte) []byte {
	data := (*queue)[0]
	(*queue)[0] = nil
	*queue = (*queue)[1:]
	return data
}

func (c *connection[In, Out]) Send(ctx context.Context, value Out) error {
	p := c.peer
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "plain WebSocket send needs a context")
	}
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if p.sealed {
		defer l.mu.Unlock()
		return p.closed()
	}
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return err
	}
	p.work.Add(1)
	defer p.work.Done()
	if p.limits.SendBackpressure {
		if err := p.awaitSend(ctx); err != nil {
			l.mu.Unlock()
			return err
		}
		defer func() { <-p.sending }()
	}
	credit := p.limits.MaxMessageBytes
	if p.encoding || p.outCount >= p.limits.OutboundQueue || !p.take(credit) {
		l.mu.Unlock()
		return busy()
	}
	p.encoding = true
	p.outCount++
	l.mu.Unlock()
	data, err := Encode(ctx, c.out, value, c.codecLimits)
	l.mu.Lock()
	defer l.mu.Unlock()
	p.encoding = false
	p.checkDeadline()
	switch {
	case p.sealed:
		err = p.closed()
	case ctx.Err() != nil:
		err = ctx.Err()
	case err != nil:
		// EncodeError also covers ordinary invalid output. Only inspect the
		// descriptor's owned cause for an isolated internal codec failure.
		if internalEncodeFailure(err) {
			p.seal(internalFailure, ws.StatusInternalError, "", false)
		}
	}
	if err != nil {
		p.outCount--
		p.refund(credit)
		return err
	}
	p.refund(credit - len(data))
	p.retained += len(data)
	p.output = append(p.output, data)
	notify(p.writable)
	return nil
}

// awaitSend waits for the turn of this Send and then for a queue slot and credit of its connection.
// After success the caller gives the turn back by receiving from p.sending. The caller holds the
// listener lock, which is free while awaitSend waits.
func (p *Peer) awaitSend(ctx context.Context) error {
	l, ended := p.listener, p.domain.Done()
	wait := func(wake <-chan struct{}, turn chan<- struct{}) (woken bool) {
		l.mu.Unlock()
		defer l.mu.Lock()
		select {
		case turn <- struct{}{}:
			return true
		case <-wake:
		case <-ctx.Done():
		case <-ended:
		}
		return false
	}
	turn := wait(nil, p.sending)
	for {
		p.checkDeadline()
		err := ctx.Err()
		if p.sealed {
			err = p.closed()
		}
		if err != nil {
			if turn {
				<-p.sending
			}
			return err
		}
		// Output leaves room for the terminal message and a full InboundQueue: input that finds no credit
		// closes the connection, or with Backpressure waits and gets no turn while Send takes what becomes
		// free. A message that is being written counts in full.
		output := (p.outCount-len(p.output)+p.limits.InboundQueue)*p.limits.MaxMessageBytes + TerminalBytes(p.limits)
		for _, data := range p.output {
			output += len(data)
		}
		held := max(p.charge+p.promised, output)
		if p.outCount < p.limits.OutboundQueue && p.limits.MaxQueuedBytes-held >= p.limits.MaxMessageBytes {
			return nil
		}
		wait(p.room, nil)
	}
}

func (c *connection[In, Out]) Close(code plain.CloseCode, reason string) error {
	p := c.peer
	if err := code.Validate(); err != nil {
		return err
	}
	if !utf8.ValidString(reason) || len(reason) > 123 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket close status or reason")
	}
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	p.checkDeadline()
	p.seal(applicationClose, ws.StatusCode(code), reason, false)
	// The application ends the input too, also after the peer closed.
	p.discardInput()
	return nil
}

func (c *connection[In, Out]) CloseWith(final Out, code plain.CloseCode) error {
	p := c.peer
	if err := code.Validate(); err != nil {
		return err
	}
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if !p.seal(applicationClose, ws.StatusCode(code), "", true) {
		defer l.mu.Unlock()
		p.discardInput()
		return p.closed()
	}
	p.preparingFinal = true
	p.work.Add(1)
	defer p.work.Done()
	ctx, cancel := context.WithDeadline(context.WithoutCancel(p.domain), p.cutoff)
	defer cancel()
	l.mu.Unlock()
	data, err := Encode(ctx, c.out, final, JSONLimits(TerminalBytes(p.limits)))
	l.mu.Lock()
	defer l.mu.Unlock()
	p.preparingFinal = false
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		p.discardOutput()
		p.class, p.closeCode = internalFailure, ws.StatusInternalError
	} else {
		p.terminal = data
	}
	notify(p.writable)
	return err
}

func (c *connection[In, Out]) ExpireAfter(after time.Duration, final Out, code plain.CloseCode) error {
	at := time.Now().Add(after)
	if err := code.Validate(); err != nil {
		return err
	}
	p := c.peer
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if p.sealed {
		defer l.mu.Unlock()
		return p.closed()
	}
	if at.Equal(p.expires) {
		installed := p.expiryFinal != nil
		l.mu.Unlock()
		if installed {
			return nil
		}
		return busy()
	}
	extension := !p.expires.IsZero() && at.After(p.expires)
	if !extension {
		p.installDeadline(at, nil, ws.StatusCode(code))
		p.checkDeadline()
		if p.sealed {
			defer l.mu.Unlock()
			return p.closed()
		}
	}
	generation := p.deadlineGeneration
	credit := TerminalBytes(p.limits)
	if p.preparingExpiry || !p.take(credit) {
		if !extension {
			p.seal(capacityExceeded, ws.StatusPolicyViolation, "", false)
		}
		l.mu.Unlock()
		return busy()
	}
	p.work.Add(1)
	defer p.work.Done()
	p.preparingExpiry = true
	l.mu.Unlock()
	data, err := Encode(p.domain, c.out, final, JSONLimits(credit))
	l.mu.Lock()
	defer l.mu.Unlock()
	p.refund(credit)
	p.preparingExpiry = false
	p.checkDeadline()
	if p.sealed || p.deadlineGeneration != generation {
		return p.closed()
	}
	if err != nil {
		if !extension || internalEncodeFailure(err) {
			p.seal(internalFailure, ws.StatusInternalError, "", false)
		}
		return err
	}
	if extension {
		p.installDeadline(at, data, ws.StatusCode(code))
	} else {
		p.expiryFinal = data
	}
	return nil
}

func internalEncodeFailure(err error) bool {
	if failure, ok := safeerror.UnwrapOwned(err).(*contract.EncodeError); ok {
		return safeerror.HasCode(failure.Unwrap(), fault.Internal)
	}
	return safeerror.HasCode(err, fault.Internal)
}

// installDeadline replaces the expiry deadline, close code, final message and
// timer. The caller holds the listener lock.
func (p *Peer) installDeadline(at time.Time, final []byte, code ws.StatusCode) {
	p.expiryTimer.stop()
	p.expires, p.expiryFinal, p.expiryCode = at, final, code
	p.deadlineGeneration++
	generation := p.deadlineGeneration
	p.expiryTimer = p.after(at, func() {
		p.listener.mu.Lock()
		defer p.listener.mu.Unlock()
		if p.deadlineGeneration == generation {
			p.checkDeadline()
		}
	})
}
