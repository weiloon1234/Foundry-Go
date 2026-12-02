package devicesocket

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
)

type workerTest struct {
	t           *testing.T
	w           *Workers
	host        *hostkit.Host
	private     ed25519.PrivateKey
	coordinator ed25519.PublicKey
}

func newWorkerTest(t *testing.T, expires time.Time, wrap func(Socket) Socket) *workerTest {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coord, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkers(signer, []Enrollment{{"worker", public, expires}}, map[string]WorkerID{"pick": "worker", "pack": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	router, err := Router(func(ctx context.Context, c Socket) error {
		if wrap != nil {
			c = wrap(c)
		}
		return w.Serve(ctx, c)
	})
	if err != nil {
		t.Fatal(err)
	}
	return &workerTest{t, w, hostkit.Start(t, router, h.DefaultServerConfig()), private, coord}
}

func (f *workerTest) frame(p *hostkit.Peer) wire.CoordinatorFrame {
	f.t.Helper()
	data, err := p.ReadText(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	var frame wire.CoordinatorFrame
	if err = json.Unmarshal(data, &frame); err != nil {
		f.t.Fatal(err)
	}
	return frame
}
func (f *workerTest) dial() (*hostkit.Peer, wire.Challenge) {
	f.t.Helper()
	p, res, err := f.host.Dial(f.t.Context(), "/workers/connect", nil)
	if err != nil || res.StatusCode != 101 {
		f.t.Fatal("upgrade failed", err)
	}
	c, ok := f.frame(p).Challenge()
	if !ok {
		f.t.Fatal("expected challenge")
	}
	return p, c
}
func (f *workerTest) send(p *hostkit.Peer, frame wire.WorkerFrame, err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	data, err := json.Marshal(frame)
	if err != nil {
		f.t.Fatal(err)
	}
	if err = p.SendText(f.t.Context(), data); err != nil {
		f.t.Fatal(err)
	}
}
func (f *workerTest) sign(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.private, data))
}
func (f *workerTest) proof(p *hostkit.Peer, c wire.Challenge) {
	frame, err := wire.WorkerFrameFromProof(wire.Proof{Credential: "worker", Signature: f.sign([]byte(strings.Join([]string{"worker/proof", c.Connection, c.Challenge, "worker", c.Nonce}, "\n")))})
	f.send(p, frame, err)
}
func (f *workerTest) login() (*hostkit.Peer, wire.Challenge) {
	f.t.Helper()
	p, c := f.dial()
	f.proof(p, c)
	if ok, selected := f.frame(p).Accepted(); !selected || ok.Connection != c.Connection {
		f.t.Fatal("proof failed")
	}
	// A business reply witnesses publication even when the peer received
	// the acceptance frame before the application reacquired its lock.
	frame, err := wire.WorkerFrameFromResult(wire.SignedBody{Signature: f.sign([]byte("worker/result\n" + c.Connection + "\n"))})
	f.send(p, frame, err)
	if _, ok := f.frame(p).Result(); !ok {
		f.t.Fatal("session was not published")
	}
	return p, c
}
func (f *workerTest) closed(p *hostkit.Peer, want int) {
	f.t.Helper()
	_, err := p.ReadText(f.t.Context())
	if got := hostkit.CloseStatus(err); got != want {
		f.t.Fatalf("close status %d, want %d", got, want)
	}
}
func (f *workerTest) denial(p *hostkit.Peer, want wire.ErrorCode, code int) {
	f.t.Helper()
	v, ok := f.frame(p).Error()
	if !ok || v.Code != want {
		f.t.Fatalf("denial %q, want %q", v.Code, want)
	}
	f.closed(p, code)
}
func (f *workerTest) revoked(p *hostkit.Peer, c wire.Challenge) {
	f.t.Helper()
	msg, ok := f.frame(p).Update()
	if !ok || msg.Connection != c.Connection || !verify(f.coordinator, []byte("worker/revoke\n"+c.Connection), msg.Signature) {
		f.t.Fatal("revocation did not authenticate this connection")
	}
	f.closed(p, 1008)
}

func TestRejectionsDeliverDeclaredFinal(t *testing.T) {
	f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
	for _, tt := range []struct {
		name, raw     string
		want          wire.ErrorCode
		status        int
		authenticated bool
	}{
		{"unknown-member", `{"type":"worker.proof","credential":"worker","signature":"","extra":true}`, wire.InvalidMessage, 1007, false},
		{"duplicate", `{"type":"worker.proof","credential":"worker","credential":"worker","signature":""}`, wire.InvalidMessage, 1007, false},
		{"unknown-tag", `{"type":"unknown"}`, wire.InvalidMessage, 1007, false},
		{"malformed", `{`, wire.InvalidMessage, 1007, false},
		{"bad-proof", `{"type":"worker.proof","credential":"worker","signature":""}`, wire.AuthFailed, 1008, false},
		{"wrong-phase", `{"type":"worker.result","body":"","signature":""}`, wire.InvalidMessage, 1008, false},
		{"bad-report", `{"type":"worker.report","body":"?","signature":""}`, wire.InvalidReport, 1008, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sub := *f
			sub.t = t
			var p *hostkit.Peer
			if tt.authenticated {
				p, _ = sub.login()
			} else {
				p, _ = sub.dial()
			}
			if err := p.SendText(t.Context(), []byte(tt.raw)); err != nil {
				t.Fatal(err)
			}
			sub.denial(p, tt.want, tt.status)
		})
	}
}

func TestReplacementAndReceiptDeduplication(t *testing.T) {
	f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
	old, c1 := f.login()
	f.w.mu.Lock()
	key := f.w.rows["worker"].current.key
	reply := Reply(f.w.rows["worker"].current.socket.Send)
	f.w.mu.Unlock()
	wait, release := make(chan struct{}), make(chan struct{})
	got := make(chan error, 1)
	frame, err := wire.WorkerFrameFromResult(wire.SignedBody{Signature: f.sign([]byte("worker/result\n" + c1.Connection + "\n"))})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := f.w.handle(t.Context(), key, frame, func(ctx context.Context, msg wire.CoordinatorFrame) error {
			close(wait)
			<-release
			return reply(ctx, msg)
		})
		got <- err
	}()
	<-wait
	next, c2 := f.login()
	f.denial(old, wire.Superseded, 1008)
	close(release)
	if err := <-got; !errors.Is(err, fault.Closed) {
		t.Fatal("delayed reply reached a successor", err)
	}
	if c1.Connection == c2.Connection {
		t.Fatal("connection identity reused")
	}
	if err := f.w.Offer(t.Context(), "worker", "pick"); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Offer(t.Context(), "worker", "pack"); err == nil {
		t.Fatal("second outstanding job admitted")
	}
	if msg, ok := f.frame(next).Offer(); !ok || msg.ID != "pick" {
		t.Fatal("wrong work assignment")
	}
	receipt, err := wire.WorkerFrameFromReceipt(wire.Receipt{ID: "pick", Signature: f.sign([]byte("work/receipt\n" + c2.Connection + "\npick"))})
	var saved wire.Receipt
	for i := range 2 {
		f.send(next, receipt, err)
		msg, ok := f.frame(next).Confirm()
		if !ok || msg.ID != "pick" || !verify(f.coordinator, []byte("work/confirm\nworker\npick"), msg.Signature) || i == 1 && msg != saved {
			t.Fatal("receipt lost its signed confirmation")
		}
		saved = msg
	}
	f.w.mu.Lock()
	count := f.w.rows["worker"].completed
	f.w.mu.Unlock()
	if count != 1 {
		t.Fatal("duplicate receipt repeated the business effect", count)
	}
	if err := f.w.Offer(t.Context(), "worker", "pick"); err == nil {
		t.Fatal("completed work offered again")
	}
	if err := f.w.Revoke("worker"); err != nil {
		t.Fatal(err)
	}
	f.revoked(next, c2)
	p, c := f.dial()
	f.proof(p, c)
	f.denial(p, wire.ApprovalChanged, 1008)
}

type pausedAcceptance struct {
	Socket
	entered, release chan struct{}
}

func (p pausedAcceptance) Send(ctx context.Context, f wire.CoordinatorFrame) error {
	err := p.Socket.Send(ctx, f)
	if _, ok := f.Accepted(); ok && err == nil {
		close(p.entered)
		<-p.release
	}
	return err
}

func TestRevokeBetweenAcceptanceAndPublication(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	f := newWorkerTest(t, time.Now().Add(time.Hour), func(c Socket) Socket { return pausedAcceptance{c, entered, release} })
	p, ch := f.dial()
	f.proof(p, ch)
	if _, ok := f.frame(p).Accepted(); !ok {
		t.Fatal("acceptance was not queued")
	}
	<-entered
	other, c := f.dial()
	f.proof(other, c)
	f.denial(other, wire.TemporarilyUnavailable, 1008)
	if err := f.w.Revoke("worker"); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Reapprove("worker"); err != nil {
		t.Fatal(err)
	}
	close(release)
	f.revoked(p, ch)
	if err := f.w.Offer(t.Context(), "worker", "pick"); err == nil {
		t.Fatal("withdrawn pending installation published after reapproval")
	}
}

func TestRevisionChangesBeforeReservation(t *testing.T) {
	f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
	ch := wire.Challenge{Connection: "c", Challenge: "h", Nonce: "n"}
	g, code := f.w.verifyProof(ch, time.Now(), wire.Proof{Credential: "worker", Signature: f.sign([]byte("worker/proof\nc\nh\nworker\nn"))})
	if code != "" {
		t.Fatal(code)
	}
	if err := f.w.Revoke("worker"); err != nil {
		t.Fatal(err)
	}
	if err := f.w.Reapprove("worker"); err != nil {
		t.Fatal(err)
	}
	if p, code := f.w.reserve(g, nil); p != nil || code != wire.ApprovalChanged {
		t.Fatal("stale verified revision reserved a session")
	}
}

func TestSessionExpiresAtGrantCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkerTest(t, time.Now().Add(time.Second), nil)
		p, _ := f.login()
		time.Sleep(time.Second)
		f.denial(p, wire.SessionExpired, 1008)
	})
}

func TestReportRequiresSignatureForCurrentRequest(t *testing.T) {
	for _, mode := range []string{"no request", "wrong session", "wrong challenge", "result signature"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
				peer, ch := f.login()
				challenge := ""
				want := wire.ChallengeConflict
				if mode != "no request" {
					if err := f.w.RequestSample(t.Context(), "worker"); err != nil {
						t.Fatal(err)
					}
					req, ok := f.frame(peer).Request()
					if !ok {
						t.Fatal("missing sample request")
					}
					challenge = req.Challenge
					want = wire.InvalidReport
				}
				input := "worker/report\n" + ch.Connection + "\n" + challenge + "\n"
				switch mode {
				case "wrong session":
					input = "worker/report\nold\n" + challenge + "\n"
				case "wrong challenge":
					input = "worker/report\n" + ch.Connection + "\nold\n"
				case "result signature":
					input = "worker/result\n" + ch.Connection + "\n"
				}
				frame, err := wire.WorkerFrameFromReport(wire.SignedBody{Challenge: challenge, Signature: f.sign([]byte(input))})
				f.send(peer, frame, err)
				f.denial(peer, want, 1008)
			})
		})
	}
}
