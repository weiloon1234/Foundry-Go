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
	switch {
	case err != nil:
		p.seal(internalFailure, ws.StatusInternalError, "", false)
	case p.authenticated:
		p.seal(normal, ws.StatusNormalClosure, "", true)
	default:
		p.seal(unproved, ws.StatusPolicyViolation, "", true)
	}
	p.listener.mu.Unlock()
	p.work.Wait()
}

func closed() error { return safeerror.NewFault(fault.Closed, "plain WebSocket is closed") }
func busy() error {
	return safeerror.NewFault(fault.Overloaded, "plain WebSocket capacity is exhausted")
}

func (c *connection[In, Out]) Read() (In, error) {
	p := c.peer
	var zero In
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if p.sealed {
		l.mu.Unlock()
		return zero, closed()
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
	if p.sealed {
		return zero, closed()
	}
	data := pop(&p.input)
	l.mu.Unlock()
	value, err := c.in.Decode(p.domain, data, c.codecLimits)
	l.mu.Lock()
	p.inCount--
	p.releaseData(data)
	p.checkDeadline()
	if p.sealed {
		return zero, closed()
	}
	if err != nil {
		if safeerror.HasCode(err, fault.Internal) || safeerror.IsPanic(err) {
			p.seal(internalFailure, ws.StatusInternalError, "", false)
		} else {
			p.seal(descriptorRejected, ws.StatusInvalidFramePayloadData, "", true)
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
		l.mu.Unlock()
		return closed()
	}
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return err
	}
	credit := p.limits.MaxMessageBytes
	if p.encoding || p.outCount >= p.limits.OutboundQueue || !p.take(credit) {
		l.mu.Unlock()
		return busy()
	}
	p.work.Add(1)
	defer p.work.Done()
	p.encoding = true
	p.outCount++
	l.mu.Unlock()
	data, err := c.out.Encode(ctx, value, c.codecLimits)
	l.mu.Lock()
	defer l.mu.Unlock()
	p.encoding = false
	p.checkDeadline()
	switch {
	case p.sealed:
		err = closed()
	case ctx.Err() != nil:
		err = ctx.Err()
	case err != nil:
		// EncodeError also covers ordinary invalid output. Only inspect the
		// descriptor's owned cause for an isolated internal codec failure.
		if failure, ok := safeerror.UnwrapOwned(err).(*contract.EncodeError); ok && safeerror.HasCode(failure.Unwrap(), fault.Internal) {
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

func (c *connection[In, Out]) MarkAuthenticated() error {
	p := c.peer
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	p.checkDeadline()
	if p.sealed {
		return closed()
	}
	if !p.authenticated {
		p.authenticated = true
		p.provisional.Release()
		p.proofTimer.stop()
	}
	return nil
}

func validCode(code plain.CloseCode) bool {
	return code == plain.NormalClosure || code == plain.PolicyViolation
}

func (c *connection[In, Out]) Close(code plain.CloseCode, reason string) error {
	p := c.peer
	if !validCode(code) || !utf8.ValidString(reason) || len(reason) > 123 {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket close status or reason")
	}
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	p.checkDeadline()
	p.seal(applicationClose, ws.StatusCode(code), reason, false)
	return nil
}

func (c *connection[In, Out]) CloseWith(final Out, code plain.CloseCode) error {
	p := c.peer
	if !validCode(code) {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket close status")
	}
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if !p.seal(applicationClose, ws.StatusCode(code), "", true) {
		l.mu.Unlock()
		return closed()
	}
	p.preparingFinal = true
	p.work.Add(1)
	defer p.work.Done()
	ctx, cancel := context.WithDeadline(context.WithoutCancel(p.domain), p.cutoff)
	defer cancel()
	l.mu.Unlock()
	data, err := c.out.Encode(ctx, final, c.codecLimits)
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

func (c *connection[In, Out]) SetDeadline(at time.Time, final Out) error {
	p := c.peer
	if at.IsZero() {
		return safeerror.NewFault(fault.Invalid, "plain WebSocket deadline is zero")
	}
	l := p.listener
	l.mu.Lock()
	p.checkDeadline()
	if p.sealed {
		l.mu.Unlock()
		return closed()
	}
	if !p.authenticated {
		l.mu.Unlock()
		return safeerror.NewFault(fault.Invalid, "plain WebSocket deadline requires authentication")
	}
	if !p.expires.IsZero() && !at.Before(p.expires) {
		preparing := p.preparingExpiry
		l.mu.Unlock()
		if preparing {
			return busy()
		}
		return nil
	}
	p.expiryTimer.stop()
	p.expires = at
	p.expiryFinal = nil
	p.deadlineGeneration++
	generation := p.deadlineGeneration
	p.expiryTimer = p.after(at, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if p.deadlineGeneration == generation {
			p.checkDeadline()
		}
	})
	p.checkDeadline()
	if p.sealed {
		l.mu.Unlock()
		return closed()
	}
	credit := p.limits.MaxMessageBytes
	if p.preparingExpiry || !p.take(credit) {
		p.seal(capacityExceeded, ws.StatusPolicyViolation, "", false)
		l.mu.Unlock()
		return busy()
	}
	p.work.Add(1)
	defer p.work.Done()
	p.preparingExpiry = true
	l.mu.Unlock()
	data, err := c.out.Encode(p.domain, final, c.codecLimits)
	l.mu.Lock()
	defer l.mu.Unlock()
	p.refund(credit)
	p.preparingExpiry = false
	p.checkDeadline()
	if p.sealed || p.deadlineGeneration != generation {
		return closed()
	}
	if err != nil {
		p.seal(internalFailure, ws.StatusInternalError, "", false)
		return err
	}
	p.expiryFinal = data
	return nil
}
