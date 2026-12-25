package devicesocket

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type WorkerID string

type SessionKey struct {
	Worker     WorkerID
	Connection string
	Generation uint64
}

type Reply func(context.Context, wire.CoordinatorFrame) error

type Enrollment struct {
	Worker     WorkerID
	Credential CredentialID
	ConnectKey *ecdsa.PublicKey
	Public     ed25519.PublicKey
	Expires    time.Time
}

type session struct {
	timerMu      sync.Mutex
	retired      bool
	stopTimer    func()
	deadlineMu   sync.Mutex
	approval     uint64
	credential   CredentialID
	renew        wire.Challenge
	key          SessionKey
	socket       Socket
	until        time.Time
	retiring     chan struct{}
	order        *offer
	request      wire.SampleRequest
	requestUntil time.Time
}

type enrollment struct {
	Enrollment
	window           time.Time
	attempts         int
	allowed          bool
	completed        uint64
	revision, next   uint64
	pending, current *session
	lastEnd          plain.CloseCause
}

// Workers owns enrollment revisions and active sessions for one application.
type Workers struct {
	mu          sync.Mutex
	failures    failures
	credentials map[CredentialID]*enrollment
	challenges  map[ChallengeID]challengeRecord
	rows        map[WorkerID]*enrollment
	signer      ed25519.PrivateKey
	orders      map[string]*order
}

type order struct {
	worker    WorkerID
	confirmed wire.CoordinatorFrame
}

// NewWorkers snapshots the known enrollments and the finite catalogue of jobs.
// Only application-declared jobs can acquire a receipt record.
func NewWorkers(signer ed25519.PrivateKey, roster []Enrollment, jobs map[string]WorkerID) (*Workers, error) {
	if len(signer) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid coordinator key")
	}
	w := &Workers{failures: workerFailures(), credentials: make(map[CredentialID]*enrollment), challenges: make(map[ChallengeID]challengeRecord), rows: make(map[WorkerID]*enrollment), signer: slices.Clone(signer), orders: make(map[string]*order)}
	credential := h.DefineQuery(credentialHeader())
	for _, e := range roster {
		if e.Worker == "" || e.ConnectKey == nil || e.ConnectKey.Curve != elliptic.P256() || e.Credential == "" || len(e.Public) != ed25519.PublicKeySize || e.Expires.IsZero() || w.rows[e.Worker] != nil || w.credentials[e.Credential] != nil {
			return nil, errors.New("invalid worker enrollment")
		}
		if _, err := h.EncodeRequestHeaders(credential, context.Background(), WorkerHeaders{Credential: e.Credential}, h.DefaultEndpointLimits().Headers); err != nil {
			return nil, errors.New("invalid worker credential header")
		}
		e.Public = slices.Clone(e.Public)
		key, err := e.ConnectKey.Bytes()
		if err != nil {
			return nil, err
		}
		e.ConnectKey, err = ecdsa.ParseUncompressedPublicKey(elliptic.P256(), key)
		if err != nil {
			return nil, err
		}
		w.rows[e.Worker] = &enrollment{Enrollment: e, allowed: true, revision: 1}
		w.credentials[e.Credential] = w.rows[e.Worker]
	}
	for id, worker := range jobs {
		if id == "" || w.rows[worker] == nil {
			return nil, errors.New("invalid work assignment")
		}
		w.orders[id] = &order{worker: worker}
	}
	return w, nil
}

func token() string {
	var data [16]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}

func decodeSignedBytes(encoded string) ([]byte, error) {
	if strings.ContainsAny(encoded, "\r\n") {
		return nil, errors.New("invalid base64url data")
	}
	return base64.RawURLEncoding.Strict().DecodeString(encoded)
}

func verify(key ed25519.PublicKey, data []byte, encoded string) bool {
	signature, err := decodeSignedBytes(encoded)
	return err == nil && ed25519.Verify(key, data, signature)
}
func (w *Workers) sign(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(w.signer, data))
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (w *Workers) reserve(id WorkerIdentity, c Socket) (*session, wire.ErrorCode) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.rows[id.Worker]
	if r == nil || !r.allowed || r.revision != id.Approval || r.Credential != id.Credential {
		return nil, wire.ApprovalChanged
	}
	if !time.Now().Before(earlier(id.SessionExpires, r.Expires)) {
		return nil, wire.SessionExpired
	}
	if r.pending != nil {
		return nil, wire.TemporarilyUnavailable
	}
	r.next++
	key := SessionKey{id.Worker, id.Connection, r.next}
	p := &session{key: key, socket: c, until: earlier(id.SessionExpires, r.Expires), approval: id.Approval, credential: id.Credential}
	r.pending = p
	return p, ""
}

// doc-example:begin plain-publish
func (w *Workers) publish(ctx context.Context, id WorkerIdentity, p *session) (*session, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.rows[p.key.Worker]
	if !r.allowed || r.revision != id.Approval || r.Credential != id.Credential || r.pending != p || ctx.Err() != nil || !time.Now().Before(p.until) {
		return nil, false
	}
	old := r.current
	r.pending, r.current = nil, p
	if old != nil {
		old.retiring = make(chan struct{})
	}
	return old, true
}

// doc-example:end plain-publish

func (w *Workers) leave(ctx context.Context, p *session) {
	p.retire()
	w.mu.Lock()
	r := w.rows[p.key.Worker]
	if r.pending == p {
		r.pending = nil
	}
	if r.current == p {
		r.current = nil
	}
	retiring := p.retiring
	w.mu.Unlock()
	if retiring != nil {
		select {
		case <-retiring:
		case <-ctx.Done():
		}
	}
}

func (w *Workers) Serve(ctx context.Context, id WorkerIdentity, c Socket) error {
	p, code := w.reserve(id, c)
	if code != "" {
		return reject(c, code)
	}
	defer w.leave(ctx, p)
	expiry, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.SessionExpired})
	if err != nil {
		return err
	}
	p.deadlineMu.Lock()
	w.mu.Lock()
	until, license := p.until, w.rows[id.Worker].Expires
	w.mu.Unlock()
	err = c.ExpireAfter(time.Until(until), expiry, plain.PolicyViolation)
	p.deadlineMu.Unlock()
	if err != nil {
		return err
	}
	accepted, err := wire.CoordinatorFrameFromAccepted(wire.Accepted{Worker: string(id.Worker), Connection: id.Connection, SessionExpires: until.Format(time.RFC3339Nano), LicenseExpires: license.Format(time.RFC3339Nano)})
	if err != nil {
		return err
	}
	if err = c.Send(ctx, accepted); err != nil {
		return err
	}
	old, ok := w.publish(ctx, id, p)
	if !ok {
		return nil
	}
	if old != nil {
		func() { defer close(old.retiring); defer old.retire(); _ = reject(old.socket, wire.Superseded) }()
	}
	w.arm(ctx, p)
	for {
		in, err := c.Read()
		if err != nil {
			w.noteEnd(id.Worker, err)
			return err
		}
		if proof, ok := in.Proof(); ok {
			code, err = w.renew(ctx, p, proof, expiry)
			if code == "" && err == nil {
				w.arm(ctx, p)
			}
		} else {
			code, err = w.handle(ctx, p.key, in, c.Send)
		}
		if err == errRetired {
			return nil
		}
		if err != nil {
			return err
		}
		if code != "" {
			return reject(c, code)
		}
	}
}

// doc-example:begin plain-close-cause
func (w *Workers) noteEnd(worker WorkerID, err error) {
	var closed *plain.ClosedError
	if !errors.As(err, &closed) {
		return // A message that the descriptor refused.
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rows[worker].lastEnd = closed.Cause
}

// doc-example:end plain-close-cause

// LastEnd returns why the worker's last connection ended, or an empty cause before the first end.
func (w *Workers) LastEnd(worker WorkerID) plain.CloseCause {
	w.mu.Lock()
	defer w.mu.Unlock()
	if row := w.rows[worker]; row != nil {
		return row.lastEnd
	}
	return ""
}

// Revoke invalidates approval before signing a notification for each detached
// connection. A failed delivery leaves the new revision in force.
func (w *Workers) Revoke(id WorkerID) error {
	w.mu.Lock()
	r := w.rows[id]
	if r == nil {
		w.mu.Unlock()
		return errors.New("unknown worker")
	}
	r.revision++
	r.allowed = false
	targets := [2]*session{r.pending, r.current}
	r.pending, r.current = nil, nil
	for _, p := range targets {
		if p != nil {
			p.retiring = make(chan struct{})
		}
	}
	w.mu.Unlock()
	var result error
	for _, p := range targets {
		if p == nil {
			continue
		}
		err := func() error {
			defer close(p.retiring)
			defer p.retire()
			message := wire.Revocation{Connection: p.key.Connection, Signature: w.sign([]byte("worker/revoke\n" + p.key.Connection))}
			frame, err := wire.CoordinatorFrameFromUpdate(message)
			if err != nil {
				_ = p.socket.Close(plain.PolicyViolation, "")
				return err
			}
			return p.socket.CloseWith(frame, revokedClose)
		}()
		result = errors.Join(result, err)
	}
	return result
}

func (w *Workers) Reapprove(id WorkerID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.rows[id]
	if r == nil || r.allowed {
		return errors.New("worker must be revoked before reapproval")
	}
	r.revision++
	r.allowed = true
	return nil
}
