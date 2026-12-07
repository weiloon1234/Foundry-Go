package devicesocket

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"

	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func startRenewal(parent context.Context, due time.Time, fire func(context.Context)) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	timer := time.AfterFunc(time.Until(due), func() {
		defer close(done)
		if ctx.Err() == nil {
			fire(ctx)
		}
	})
	stop := sync.OnceFunc(func() {
		cancel()
		if timer.Stop() {
			close(done)
		}
	})
	return func() { stop(); <-done }
}

func (p *session) retire() {
	p.timerMu.Lock()
	p.retired = true
	stop := p.stopTimer
	p.timerMu.Unlock()
	if stop != nil {
		stop()
	}
}

// The handler alone rearms. Concurrent retirement can join the same arm.
func (w *Workers) arm(ctx context.Context, p *session) {
	p.timerMu.Lock()
	stop := p.stopTimer
	p.timerMu.Unlock()
	if stop != nil {
		stop()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	row := w.rows[p.key.Worker]
	due := p.until.Add(-30 * time.Second)
	if w.live(p.key.Worker) != p || !row.Expires.After(p.until) || !due.After(time.Now()) {
		return
	}
	p.timerMu.Lock()
	defer p.timerMu.Unlock()
	if !p.retired {
		p.stopTimer = startRenewal(ctx, due, func(ctx context.Context) { w.requestRenewal(ctx, p) })
	}
}

func (w *Workers) requestRenewal(ctx context.Context, p *session) {
	w.mu.Lock()
	row := w.rows[p.key.Worker]
	if ctx.Err() != nil || w.live(p.key.Worker) != p || row.revision != p.approval || row.Credential != p.credential || !row.Expires.After(p.until) || p.renew.Challenge != "" {
		w.mu.Unlock()
		return
	}
	c := wire.Challenge{Connection: p.key.Connection, Challenge: token(), Nonce: token()}
	p.renew = c
	w.mu.Unlock()
	frame, err := wire.CoordinatorFrameFromChallenge(c)
	if err == nil {
		err = p.socket.Send(ctx, frame)
	}
	if err != nil {
		w.mu.Lock()
		if p.renew == c {
			p.renew = wire.Challenge{}
		}
		w.mu.Unlock()
	}
}

func (w *Workers) renew(ctx context.Context, p *session, proof wire.Proof, final wire.CoordinatorFrame) (wire.ErrorCode, error) {
	p.deadlineMu.Lock()
	defer p.deadlineMu.Unlock()
	w.mu.Lock()
	row := w.rows[p.key.Worker]
	c := p.renew
	if w.live(p.key.Worker) != p || row.revision != p.approval {
		w.mu.Unlock()
		return "", errRetired
	}
	if c.Challenge == "" || c.Challenge != proof.Challenge || proof.Credential != string(p.credential) {
		w.mu.Unlock()
		return wire.ChallengeConflict, nil
	}
	p.renew = wire.Challenge{}
	public := row.ConnectKey
	w.mu.Unlock()
	sig, err := decodeSignedBytes(proof.Signature)
	digest := sha256.Sum256([]byte(strings.Join([]string{"worker/renew", c.Connection, c.Challenge, proof.Credential, c.Nonce}, "\n")))
	if err != nil || !ecdsa.VerifyASN1(public, digest[:], sig) {
		return wire.AuthFailed, nil
	}
	w.mu.Lock()
	if w.live(p.key.Worker) != p || row.revision != p.approval {
		w.mu.Unlock()
		return "", errRetired
	}
	next := earlier(time.Now().Add(15*time.Minute), row.Expires)
	advances := next.After(p.until)
	w.mu.Unlock()
	if !advances {
		return "", nil
	}
	if err = p.socket.ExpireAfter(time.Until(next), final, plain.PolicyViolation); err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.live(p.key.Worker) != p || row.revision != p.approval || ctx.Err() != nil {
		return "", errRetired
	}
	p.until = earlier(next, row.Expires)
	return "", nil
}

// ShortenLicense narrows application authority immediately and updates the
// captured runtime deadlines outside the registry lock.
func (w *Workers) ShortenLicense(id WorkerID, at time.Time) error {
	w.mu.Lock()
	r := w.rows[id]
	if r == nil || at.IsZero() || !at.Before(r.Expires) {
		w.mu.Unlock()
		return errors.New("invalid licence reduction")
	}
	r.Expires = at
	targets := [2]*session{r.pending, r.current}
	for _, p := range targets {
		if p != nil {
			p.until = earlier(p.until, at)
		}
	}
	w.mu.Unlock()
	final, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.SessionExpired})
	if err != nil {
		return err
	}
	var result error
	for _, p := range targets {
		if p == nil {
			continue
		}
		p.deadlineMu.Lock()
		w.mu.Lock()
		until := p.until
		w.mu.Unlock()
		err = p.socket.ExpireAfter(time.Until(until), final, plain.PolicyViolation)
		p.deadlineMu.Unlock()
		result = errors.Join(result, err)
	}
	return result
}
