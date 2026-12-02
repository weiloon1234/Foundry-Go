package plainsocket

import (
	"context"
	"io"
	"time"
	"unicode/utf8"

	ws "github.com/coder/websocket"
)

func (p *Peer) lost(class closeClass) {
	p.listener.mu.Lock()
	defer p.listener.mu.Unlock()
	p.seal(class, ws.StatusAbnormalClosure, "", false)
}

func (p *Peer) heartbeat(ctx context.Context) {
	ticks := time.NewTicker(p.limits.PingInterval)
	defer ticks.Stop()
	for {
		select {
		case <-p.domain.Done():
			return
		case <-ticks.C:
			ctx, cancel := context.WithTimeout(ctx, p.limits.PongTimeout)
			err := p.wire.Ping(ctx)
			timedOut := ctx.Err() == context.DeadlineExceeded
			cancel()
			if err != nil {
				code := ws.StatusAbnormalClosure
				if timedOut {
					code = ws.StatusCode(p.limits.PongTimeoutCode)
				}
				p.listener.mu.Lock()
				p.seal(heartbeatTimeout, code, "", false)
				p.listener.mu.Unlock()
				return
			}
		}
	}
}

func (p *Peer) write(ctx context.Context) {
	defer func() {
		_ = p.physical.Close()
		_ = p.wire.CloseNow()
		p.listener.mu.Lock()
		p.wireDone = true
		p.closeTimer.stop()
		p.listener.mu.Unlock()
	}()
	for {
		p.listener.mu.Lock()
		p.checkDeadline()
		if len(p.output) > 0 && !p.preparingFinal {
			data := pop(&p.output)
			p.listener.mu.Unlock()
			writeCtx, cancel := context.WithTimeout(ctx, p.limits.WriteTimeout)
			err := p.wire.Write(writeCtx, ws.MessageText, data)
			cancel()
			p.listener.mu.Lock()
			p.releaseData(data)
			p.outCount--
			p.listener.mu.Unlock()
			if err != nil {
				p.lost(transportLost)
				return
			}
			continue
		}
		if p.sealed && !p.preparingFinal {
			data, code, reason := p.terminal, p.closeCode, p.reason
			p.listener.mu.Unlock()
			if data != nil {
				err := p.wire.Write(ctx, ws.MessageText, data)
				p.listener.mu.Lock()
				p.terminal = nil
				p.listener.mu.Unlock()
				if err != nil {
					return
				}
			}
			if code != ws.StatusAbnormalClosure {
				_ = p.wire.Close(code, reason)
			}
			return
		}
		p.listener.mu.Unlock()
		<-p.writable
	}
}

func (p *Peer) receive(ctx context.Context) {
	err := p.readMessages(ctx)
	if ws.CloseStatus(err) != -1 {
		p.lost(peerClose)
	} else {
		p.lost(transportLost)
	}
}

func (p *Peer) readMessages(ctx context.Context) error {
	for {
		kind, r, err := p.wire.Reader(ctx)
		if err != nil {
			return err
		}
		headerAt := time.Now()
		p.listener.mu.Lock()
		p.checkDeadline()
		if !p.sealed {
			rate := p.limits.MessagesPerSecond
			if !p.bucket.Take(headerAt.Sub(p.lastMessage).Seconds(), rate, rate) {
				p.seal(rateExceeded, ws.StatusPolicyViolation, "", false)
			}
			p.lastMessage = headerAt
		}
		if !p.sealed && kind != ws.MessageText {
			p.seal(binaryFrame, ws.StatusUnsupportedData, "", false)
		}
		if !p.sealed && p.inCount >= p.limits.InboundQueue {
			p.seal(capacityExceeded, ws.StatusTryAgainLater, "", false)
		}
		if p.sealed {
			p.listener.mu.Unlock()
			if _, err := io.Copy(io.Discard, r); err != nil {
				return err
			}
			continue
		}
		p.inCount++
		p.beginAssembly(headerAt.Add(p.limits.AssemblyTimeout))
		p.listener.mu.Unlock()
		if err := p.assemble(r); err != nil {
			return err
		}
	}
}

func (p *Peer) assemble(r io.Reader) error {
	var scratch [4096]byte
	var data []byte
	l := p.listener
	for {
		l.mu.Lock()
		if p.sealed {
			p.releaseData(data)
			p.inCount--
			l.mu.Unlock()
			_, err := io.Copy(io.Discard, r)
			return err
		}
		credit := min(len(scratch), p.available(), p.limits.MaxMessageBytes-len(data))
		if credit == 0 && len(data) < p.limits.MaxMessageBytes {
			p.seal(capacityExceeded, ws.StatusTryAgainLater, "", false)
			p.releaseData(data)
			p.inCount--
			l.mu.Unlock()
			return busy()
		}
		p.take(credit)
		l.mu.Unlock()
		n, err := r.Read(scratch[:max(1, credit)])
		l.mu.Lock()
		if credit == 0 && n > 0 {
			p.seal(oversized, ws.StatusMessageTooBig, "", false)
		} else {
			p.refund(credit - n)
			data = append(data, scratch[:n]...)
			p.retained += n
		}
		if !p.assemblyUntil.IsZero() && !time.Now().Before(p.assemblyUntil) {
			p.seal(assemblyTimeout, ws.StatusPolicyViolation, "", false)
		}
		if err != nil {
			p.endAssembly()
		}
		if err == io.EOF && !p.sealed && utf8.Valid(data) {
			p.input = append(p.input, data)
			notify(p.readable)
			l.mu.Unlock()
			return nil
		}
		if err != nil {
			if err == io.EOF {
				p.seal(invalidText, ws.StatusInvalidFramePayloadData, "", false)
			}
			p.releaseData(data)
			p.inCount--
			l.mu.Unlock()
			if err == io.EOF {
				return nil
			}
			return err
		}
		l.mu.Unlock()
	}
}

func (p *Peer) beginAssembly(at time.Time) {
	p.assemblyUntil = at
	var timer *ownedTimer
	timer = p.after(at, func() {
		p.listener.mu.Lock()
		defer p.listener.mu.Unlock()
		if p.assembling == timer {
			p.seal(assemblyTimeout, ws.StatusPolicyViolation, "", false)
		}
	})
	p.assembling = timer
}

func (p *Peer) endAssembly() {
	p.assembling.stop()
	p.assembling = nil
	p.assemblyUntil = time.Time{}
}
