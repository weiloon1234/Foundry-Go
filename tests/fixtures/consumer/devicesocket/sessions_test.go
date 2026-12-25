package devicesocket

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	stdhttp "net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type workerTest struct {
	t           *testing.T
	w           *Workers
	router      *h.Router
	connect     *ecdsa.PrivateKey
	host        *hostkit.Host
	private     ed25519.PrivateKey
	coordinator ed25519.PublicKey
}

func newWorkerTest(t *testing.T, expires time.Time, wrap func(Socket) Socket, onExit ...func(WorkerIdentity)) *workerTest {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coord, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	connect, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWorkers(signer, []Enrollment{{Worker: "worker", Credential: "lab-42", ConnectKey: &connect.PublicKey, Public: public, Expires: expires}}, map[string]WorkerID{"pick": "worker", "pack": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := w.registration(func(ctx context.Context, id WorkerIdentity, c Socket) error {
		for _, notify := range onExit {
			defer notify(id)
		}
		if wrap != nil {
			c = wrap(c)
		}
		return w.Serve(ctx, id, c)
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := h.NewRouter(reg, w.challengeRoute())
	if err != nil {
		t.Fatal(err)
	}
	return &workerTest{t: t, w: w, router: router, connect: connect, host: hostkit.Start(t, router, h.DefaultServerConfig()), private: private, coordinator: coord}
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
	c := fetchChallenge(f.t, f.router, "lab-42")
	headers := signedHeaders(f.t, f.connect, "lab-42", c)
	p, res, err := f.host.Dial(f.t.Context(), "/workers/connect", headers)
	if err != nil || res.StatusCode != 101 {
		f.t.Fatal("upgrade failed", err)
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
func fetchChallenge(t *testing.T, router *h.Router, id CredentialID) wire.Challenge {
	t.Helper()
	r := httptest.NewRequest("POST", "/workers/challenge?credential="+url.QueryEscape(string(id)), nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, r)
	var c wire.Challenge
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &c) != nil || c.Challenge == "" || c.Nonce == "" {
		t.Fatal("HTTP challenge failed", rec.Code, rec.Body.String())
	}
	return c
}

func signedHeaders(t *testing.T, key *ecdsa.PrivateKey, id CredentialID, c wire.Challenge) stdhttp.Header {
	t.Helper()
	signed := strings.Join([]string{"worker/connect", c.Connection, c.Challenge, string(id), c.Nonce}, "\n")
	digest := sha256.Sum256([]byte(signed))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	headers, err := h.EncodeRequestHeaders(WorkerHeaderFields(), t.Context(), WorkerHeaders{id, ChallengeID(c.Challenge), sig}, h.DefaultEndpointLimits().Headers)
	if err != nil {
		t.Fatal(err)
	}
	return headers
}

func (f *workerTest) login() (*hostkit.Peer, wire.Challenge) {
	f.t.Helper()
	p, c := f.dial()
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
	f.closed(p, int(revokedClose))
}

func TestRejectionsDeliverDeclaredFinal(t *testing.T) {
	for _, tt := range []struct {
		name, raw string
		want      wire.ErrorCode
		status    int
	}{
		{"unknown-member", `{"type":"auth.prove","challenge":"c","credential":"worker","signature":"","extra":true}`, wire.InvalidMessage, 1007},
		{"duplicate", `{"type":"auth.prove","challenge":"c","credential":"worker","credential":"worker","signature":""}`, wire.InvalidMessage, 1007},
		{"unknown-tag", `{"type":"unknown"}`, wire.InvalidMessage, 1007},
		{"malformed", `{`, wire.InvalidMessage, 1007},
		{"bad-report", `{"type":"worker.report","body":"?","signature":""}`, wire.InvalidReport, 1008},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
				p, _ := f.login()
				if err := p.SendText(t.Context(), []byte(tt.raw)); err != nil {
					t.Fatal(err)
				}
				f.denial(p, tt.want, tt.status)
			})
		})
	}
}

func TestReplacementAndReceiptDeduplication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
		f.denial(old, wire.Superseded, int(supersededClose))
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
	})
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
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		f := newWorkerTest(t, time.Now().Add(time.Hour), func(c Socket) Socket { return pausedAcceptance{c, entered, release} })
		p, ch := f.dial()
		if _, ok := f.frame(p).Accepted(); !ok {
			t.Fatal("acceptance was not queued")
		}
		<-entered
		other, _ := f.dial()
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
	})
}

func TestRevisionChangesBeforeReservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
		ch := fetchChallenge(t, f.router, "lab-42")
		headers := signedHeaders(t, f.connect, "lab-42", ch)
		var sig ProofSignature
		if err := sig.UnmarshalText([]byte(headers.Get("X-Worker-Signature"))); err != nil {
			t.Fatal(err)
		}
		g, err := f.w.Admit(t.Context(), WorkerHeaders{"lab-42", ChallengeID(ch.Challenge), sig})
		if err != nil {
			t.Fatal(err)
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
	})
}

func TestSessionExpiresAtGrantCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkerTest(t, time.Now().Add(time.Second), nil)
		p, _ := f.login()
		time.Sleep(time.Second)
		f.denial(p, wire.SessionExpired, 1008)
		synctest.Wait()
		if end := f.w.LastEnd("worker"); end != plain.Expired {
			t.Fatalf("the worker's row says %q", end)
		}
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

func TestHTTPAdmissionIdentitiesAndRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		public, signer, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		roster := []Enrollment{
			{Worker: "worker-a", Credential: "lab-42", Public: public, ConnectKey: &key.PublicKey, Expires: time.Now().Add(time.Hour)},
			{Worker: "worker-b", Credential: "lab-43", Public: public, ConnectKey: &key.PublicKey, Expires: time.Now().Add(time.Hour)},
		}
		w, err := NewWorkers(signer, roster, nil)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan WorkerIdentity, 2)
		reg, err := w.registration(func(ctx context.Context, id WorkerIdentity, _ Socket) error { entered <- id; <-ctx.Done(); return nil })
		if err != nil {
			t.Fatal(err)
		}
		router, err := h.NewRouter(reg, w.challengeRoute())
		if err != nil {
			t.Fatal(err)
		}
		host := hostkit.Start(t, router, h.DefaultServerConfig())
		headers := func(id CredentialID) stdhttp.Header { return signedHeaders(t, key, id, fetchChallenge(t, router, id)) }
		denied := func(in stdhttp.Header, status int, code h.ErrorCode) {
			t.Helper()
			peer, res, err := host.Dial(ctx, "/workers/connect", in)
			if peer != nil || err == nil || res == nil || res.StatusCode != status {
				t.Fatalf("expected HTTP %d, got %v (%v)", status, res, err)
			}
			defer res.Body.Close()
			var envelope h.ErrorResponse
			if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil || envelope.Code != code || envelope.Status != status || envelope.RequestID == "" || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected HTTP rejection: %+v, %v", envelope, err)
			}
			if res.Header.Get("Retry-After") != "" {
				t.Fatal("custom denial acquired limiter headers")
			}
		}
		good := headers("lab-42")
		bad := good.Clone()
		bad.Set("X-Worker-Signature", "AA")
		denied(bad, 401, "worker_bad_proof")
		bad.Set("X-Worker-Credential", "unknown")
		denied(bad, 401, "worker_bad_proof")
		dial := func(in stdhttp.Header, want Enrollment) {
			t.Helper()
			if _, _, err := host.Dial(ctx, "/workers/connect", in); err != nil {
				t.Fatal(err)
			}
			if id := <-entered; id.Worker != want.Worker || id.Credential != want.Credential || id.Connection == "" || id.Approval != 1 {
				t.Fatal("incorrect admitted identity", id)
			}
		}
		second := headers("lab-43")
		expected := map[string]Enrollment{}
		for i, request := range []stdhttp.Header{good, second} {
			record := w.challenges[ChallengeID(request.Get("X-Worker-Challenge"))]
			expected[record.Connection] = roster[i]
		}
		results := make(chan error, 2)
		for _, request := range []stdhttp.Header{good, second} {
			go func() { _, _, err := host.Dial(ctx, "/workers/connect", request); results <- err }()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
			id := <-entered
			want, ok := expected[id.Connection]
			if !ok || id.Worker != want.Worker || id.Credential != want.Credential {
				t.Fatal("crossed request identities", id)
			}
			delete(expected, id.Connection)
		}
		denied(good, 409, "worker_challenge_conflict")
		revoked := headers("lab-42")
		if err := w.Revoke("worker-a"); err != nil {
			t.Fatal(err)
		}
		denied(revoked, 403, "worker_revoked")
		if err := w.Reapprove("worker-a"); err != nil {
			t.Fatal(err)
		}
		for range 28 {
			denied(good, 409, "worker_challenge_conflict")
		}
		denied(good, 429, "worker_quota")
		dial(headers("lab-43"), roster[1])
	})
}

func TestRenewalUsesCurrentIdentityAndCutoff(t *testing.T) {
	for _, mode := range []string{"renew", "miss", "shorten", "licence cap"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				life := time.Hour
				if mode == "licence cap" {
					life = 20 * time.Second
				}
				f := newWorkerTest(t, now.Add(life), nil)
				p, identity := f.login()
				next := make(chan wire.CoordinatorFrame, 1)
				read := func() { go func() { next <- f.frame(p) }() }
				read()
				if mode == "licence cap" {
					time.Sleep(life)
					if terminal, ok := (<-next).Error(); !ok || terminal.Code != wire.SessionExpired {
						t.Fatal("short licence armed renewal")
					}
					f.closed(p, 1008)
					return
				}
				time.Sleep(15*time.Minute - 30*time.Second)
				ch, ok := (<-next).Challenge()
				if !ok || ch.Connection != identity.Connection || ch.Nonce == "" {
					t.Fatal("quiet worker lost renewal")
				}
				if mode == "miss" {
					read()
					time.Sleep(30 * time.Second)
					if v, ok := (<-next).Error(); !ok || v.Code != wire.SessionExpired {
						t.Fatal("missed renewal lost expiry final")
					}
					f.closed(p, 1008)
					return
				}
				input := strings.Join([]string{"worker/renew", identity.Connection, ch.Challenge, "lab-42", ch.Nonce}, "\n")
				digest := sha256.Sum256([]byte(input))
				sig, err := ecdsa.SignASN1(rand.Reader, f.connect, digest[:])
				if err != nil {
					t.Fatal(err)
				}
				frame, err := wire.WorkerFrameFromProof(wire.Proof{Challenge: ch.Challenge, Credential: "lab-42", Signature: base64.RawURLEncoding.EncodeToString(sig)})
				f.send(p, frame, err)
				synctest.Wait()
				f.w.mu.Lock()
				session := f.w.live("worker")
				if session == nil || session.renew.Challenge != "" || !session.until.Equal(time.Now().Add(15*time.Minute)) {
					f.w.mu.Unlock()
					t.Fatal("renewal did not publish extended authority")
				}
				f.w.mu.Unlock()
				if mode == "shorten" {
					if err := f.w.ShortenLicense("worker", time.Now().Add(5*time.Second)); err != nil {
						t.Fatal(err)
					}
					time.Sleep(5 * time.Second)
					f.denial(p, wire.SessionExpired, 1008)
				} else {
					read()
					time.Sleep(15*time.Minute - 30*time.Second)
					second, ok := (<-next).Challenge()
					if !ok || second.Challenge == ch.Challenge {
						t.Fatal("renewal did not schedule a fresh challenge")
					}
				}
			})
		})
	}
}

type pausedRenewal struct {
	Socket
	entered, canceled, release chan struct{}
}

func (s pausedRenewal) Send(ctx context.Context, frame wire.CoordinatorFrame) error {
	if _, ok := frame.Challenge(); ok {
		close(s.entered)
		<-ctx.Done()
		close(s.canceled)
		<-s.release
	}
	return s.Socket.Send(ctx, frame)
}

func TestReplacementJoinsRenewalBeforeHandlerExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		exited := make(chan string, 2)
		f := newWorkerTest(t, time.Now().Add(time.Hour), func(s Socket) Socket { return pausedRenewal{s, entered, canceled, release} }, func(id WorkerIdentity) { exited <- id.Connection })
		old, original := f.login()
		closed := make(chan struct{})
		go func() { f.denial(old, wire.Superseded, int(supersededClose)); close(closed) }()
		time.Sleep(15*time.Minute - 30*time.Second)
		<-entered
		newPeer, _ := f.dial()
		if _, ok := f.frame(newPeer).Accepted(); !ok {
			t.Fatal("missing replacement acceptance")
		}
		<-canceled
		<-closed
		// The successor publishes before retiring its predecessor, then joins it
		// before serving business messages.
		f.w.mu.Lock()
		target := f.w.rows["worker"].current
		f.w.mu.Unlock()
		frame, err := wire.WorkerFrameFromResult(wire.SignedBody{Signature: f.sign([]byte("worker/result\n" + target.key.Connection + "\n"))})
		f.send(newPeer, frame, err)
		ack := make(chan wire.CoordinatorFrame, 1)
		go func() { ack <- f.frame(newPeer) }()
		synctest.Wait()
		select {
		case <-exited:
			t.Fatal("handler released its dependencies before renewal exited")
		case <-ack:
			t.Fatal("replacement released running renewal")
		default:
		}
		close(release)
		if got := <-exited; got != original.Connection {
			t.Fatal("wrong handler retired", got)
		}
		if _, ok := (<-ack).Result(); !ok {
			t.Fatal("replacement did not finish retiring prior session")
		}
	})
}

type beforeAcceptance struct {
	Socket
	entered, release chan struct{}
}

func (s beforeAcceptance) Send(ctx context.Context, frame wire.CoordinatorFrame) error {
	if _, ok := frame.Accepted(); ok {
		close(s.entered)
		<-s.release
	}
	return s.Socket.Send(ctx, frame)
}

func TestRevokedBeforeAcceptanceCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		f := newWorkerTest(t, time.Now().Add(time.Hour), func(c Socket) Socket { return beforeAcceptance{c, entered, release} })
		p, ch := f.dial()
		<-entered
		if err := f.w.Revoke("worker"); err != nil {
			t.Fatal(err)
		}
		close(release)
		f.revoked(p, ch)
	})
}

func TestEnrollmentRequiresEncodableCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		public, signer, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		connect, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		row := Enrollment{Worker: "worker", Public: public, ConnectKey: &connect.PublicKey, Expires: time.Now().Add(time.Hour)}
		for _, id := range []CredentialID{" lab-42 ", "café", "lab\n42", CredentialID(strings.Repeat("x", h.DefaultEndpointLimits().Headers.FieldBytes+1))} {
			row.Credential = id
			if w, err := NewWorkers(signer, []Enrollment{row}, nil); err == nil || w != nil {
				t.Fatal("enrolled a credential the client cannot send")
			}
		}
		row.Credential = "lab-42"
		w, err := NewWorkers(signer, []Enrollment{row}, nil)
		if err != nil {
			t.Fatal(err)
		}
		challenge, err := w.issue(row.Credential)
		if err != nil {
			t.Fatal(err)
		}
		if got := signedHeaders(t, connect, row.Credential, challenge).Get("X-Worker-Credential"); got != string(row.Credential) {
			t.Fatalf("encoded credential = %q", got)
		}
	})
}

func TestChallengeConsumeHasOneWinner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
		ch := fetchChallenge(t, f.router, "lab-42")
		headers := signedHeaders(t, f.connect, "lab-42", ch)
		var sig ProofSignature
		if err := sig.UnmarshalText([]byte(headers.Get("X-Worker-Signature"))); err != nil {
			t.Fatal(err)
		}
		in := WorkerHeaders{"lab-42", ChallengeID(ch.Challenge), sig}
		var records [2]challengeRecord
		for i := range records {
			r, err := f.w.lookup(in)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte(strings.Join([]string{"worker/connect", ch.Connection, ch.Challenge, "lab-42", ch.Nonce}, "\n")))
			if !ecdsa.VerifyASN1(r.row.ConnectKey, digest[:], sig) {
				t.Fatal("signature invalid")
			}
			records[i] = r
		}
		results := make(chan error, 2)
		for _, r := range records {
			go func() { _, err := f.w.consume(in, r); results <- err }()
		}
		a, b := <-results, <-results
		if a != nil {
			a, b = b, a
		}
		if a != nil || b != f.w.failures.conflict {
			t.Fatal("single-use challenge lost ownership", a, b)
		}
	})
}

func TestPublishedHandleCalledFromRegistry(t *testing.T) {
	for _, mode := range []string{"close", "final", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
				p, _ := f.login()
				ordinary, _ := wire.CoordinatorFrameFromRequest(wire.SampleRequest{Challenge: "registry"})
				final, _ := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.SessionExpired})
				done := make(chan error, 1)
				proceed := make(chan struct{})
				go func() {
					f.w.mu.Lock()
					c := f.w.live("worker").socket
					f.w.mu.Unlock()
					if err := c.ExpireAfter(time.Second, final, 4101); err != nil {
						done <- err
						return
					}
					if err := c.Send(t.Context(), ordinary); err != nil {
						done <- err
						return
					}
					<-proceed
					switch mode {
					case "close":
						done <- c.Close(4000, "registry")
					case "final":
						done <- c.CloseWith(final, 4999)
					default:
						done <- nil
					}
				}()
				if v, ok := f.frame(p).Request(); !ok || v.Challenge != "registry" {
					t.Fatal("registry send missing")
				}
				close(proceed)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "close":
					f.closed(p, 4000)
				case "final":
					f.denial(p, wire.SessionExpired, 4999)
				default:
					time.Sleep(time.Second)
					f.denial(p, wire.SessionExpired, 4101)
				}
			})
		})
	}
}

func TestAdmissionConsumesChallengeBeforeTransportOrCapacityFailure(t *testing.T) {
	for _, mode := range []string{"capacity", "transport"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newWorkerTest(t, time.Now().Add(time.Hour), nil)
				limits := plain.DefaultLimits()
				limits.MaxConnections, limits.MaxConnectionsPerIP = 1, 1
				damage := h.DefineMiddleware("test.version", func(next stdhttp.Handler) (stdhttp.Handler, error) {
					return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
						if r.Header.Get("X-Test-Version") != "" {
							r.Header.Set("Sec-WebSocket-Version", "0")
						}
						next.ServeHTTP(w, r)
					}), nil
				})
				r := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Access: h.Public, Method: h.GET}, h.StaticPath("/workers/connect"), h.Use(damage))
				reject, _ := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
				reg := h.HandlePlainWebSocket(r, f.w.admission(), limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), reject, f.w.Serve, h.Errors(f.w.failures.conflict))
				router, err := h.NewRouter(reg, f.w.challengeRoute())
				if err != nil {
					t.Fatal(err)
				}
				host := hostkit.Start(t, router, h.DefaultServerConfig())
				headers := func() stdhttp.Header {
					return signedHeaders(t, f.connect, "lab-42", fetchChallenge(t, router, "lab-42"))
				}
				if mode == "capacity" {
					if _, _, err := host.Dial(t.Context(), "/workers/connect", headers()); err != nil {
						t.Fatal(err)
					}
				}
				in := headers()
				want := 503
				if mode == "transport" {
					in.Set("X-Test-Version", "invalid")
					want = 400
				}
				_, res, err := host.Dial(t.Context(), "/workers/connect", in)
				if err == nil || res == nil || res.StatusCode != want {
					t.Fatalf("%s: %v %v", mode, res, err)
				}
				res.Body.Close()
				in.Del("X-Test-Version")
				_, res, err = host.Dial(t.Context(), "/workers/connect", in)
				if err == nil || res == nil || res.StatusCode != 409 {
					t.Fatal("consumed challenge admitted", res, err)
				}
				res.Body.Close()
			})
		})
	}
}
