package devicesocket_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	h "github.com/weiloon1234/Foundry-Go/http"
	hostkit "github.com/weiloon1234/Foundry-Go/testkit/websocket/plain"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func TestSignedWorkerExchange(t *testing.T) {
	synctest.Test(t, signedWorkerExchange)
}

func signedWorkerExchange(t *testing.T) {
	public, worker, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credential := "  Lab_e\u0301-ß  "
	workers, err := devicesocket.NewWorkers(signer, []devicesocket.Enrollment{{Credential: devicesocket.WorkerID(credential), Public: public, Expires: time.Now().Add(time.Hour)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	connected := make(chan devicesocket.Socket, 1)
	router, err := devicesocket.Router(func(ctx context.Context, c devicesocket.Socket) error { connected <- c; return workers.Serve(ctx, c) })
	if err != nil {
		t.Fatal(err)
	}
	// doc-example:begin plain-test-dial
	host := hostkit.Start(t, router, h.DefaultServerConfig())
	peer, res, err := host.Dial(t.Context(), "/workers/connect", nil)
	if err != nil || res.StatusCode != 101 {
		t.Fatal("upgrade failed", err)
	}
	// doc-example:end plain-test-dial
	receive := func() wire.CoordinatorFrame {
		t.Helper()
		raw, err := peer.ReadText(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var frame wire.CoordinatorFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	challenge, ok := receive().Challenge()
	if !ok {
		t.Fatal("missing challenge")
	}
	time.Sleep(9 * time.Second) // Inside the ten-second proof window on the test clock.
	proofBytes := bytes.Join([][]byte{[]byte("worker/proof"), []byte(challenge.Connection), []byte(challenge.Challenge), []byte(credential), []byte(challenge.Nonce)}, []byte{'\n'})
	sign := func(data []byte) string { return base64.RawURLEncoding.EncodeToString(ed25519.Sign(worker, data)) }
	escaped := func(text string) string { return strconv.QuoteToASCII(text) }
	proof := `{"type":"worker.proof","credential":` + escaped(credential) + `,"signature":"` + sign(proofBytes) + `"}`
	if err := peer.SendText(t.Context(), []byte(proof)); err != nil {
		t.Fatal(err)
	}
	accepted, ok := receive().Accepted()
	if !ok || accepted.Connection != challenge.Connection {
		t.Fatal("signed proof was rejected")
	}
	barrier, err := wire.WorkerFrameFromResult(wire.SignedBody{Signature: sign([]byte("worker/result\n" + challenge.Connection + "\n"))})
	if err != nil {
		t.Fatal(err)
	}
	barrierJSON, err := barrier.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err = peer.SendText(t.Context(), barrierJSON); err != nil {
		t.Fatal(err)
	}
	if _, ok := receive().Result(); !ok {
		t.Fatal("session failed to publish")
	}
	if err := workers.RequestSample(t.Context(), devicesocket.WorkerID(credential)); err != nil {
		t.Fatal(err)
	}
	request, ok := receive().Request()
	if !ok {
		t.Fatal("expected sample request")
	}
	for _, msg := range []struct {
		tag, domain, replyDomain, identity string
		data                               []byte
	}{
		{"worker.report", "worker/report", "coordinator/report-ack", challenge.Connection + "\n" + request.Challenge, []byte{0xfb, 0xff, 0, 10, 0x80}},
		{"worker.result", "worker/result", "coordinator/result-ack", challenge.Connection, []byte(" {\n \"text\" : \"e\\u0301\" }\n")},
	} {
		body := base64.RawURLEncoding.EncodeToString(msg.data)
		// Escape the first base64url character in the outer JSON.
		body = strings.Replace(body, body[:1], `\u00`+strconv.FormatInt(int64(body[0]), 16), 1)
		challengeField := ""
		if msg.tag == "worker.report" {
			challengeField = `,"challenge":"` + request.Challenge + `"`
		}
		signed := bytes.Join([][]byte{[]byte(msg.domain), []byte(msg.identity), msg.data}, []byte{'\n'})
		raw := `{"type":"` + msg.tag + `"` + challengeField + `,"body":"` + body + `","signature":"` + sign(signed) + `"}`
		if err := peer.SendText(t.Context(), []byte(raw)); err != nil {
			t.Fatal(err)
		}
		reply := receive()
		ack, ok := reply.Ack()
		if msg.tag == "worker.result" {
			ack, ok = reply.Result()
		}
		sig, err := base64.RawURLEncoding.Strict().DecodeString(ack.Signature)
		ackBytes := bytes.Join([][]byte{[]byte(msg.replyDomain), []byte(msg.identity), msg.data}, []byte{'\n'})
		if !ok || err != nil || !ed25519.Verify(server, ackBytes, sig) {
			t.Fatal("reply did not authenticate the original bytes")
		}
	}
	if err := (<-connected).Close(plain.NormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	_, err = peer.ReadText(t.Context())
	if hostkit.CloseStatus(err) != 1000 {
		t.Fatal("expected normal closure", err)
	}
}
