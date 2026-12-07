package oauth

import (
	"context"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/httpclient"
)

func TestProviderDocumentRejectsTrailingData(t *testing.T) {
	for _, suffix := range []string{"}", "]", "{}", "null", "true", "garbage"} {
		var target map[string]json.RawMessage
		if err := decodeDocument([]byte(`{"sub":"member"}`+suffix), &target); err == nil {
			t.Fatal("provider document accepted trailing data", suffix)
		}
	}
	var target map[string]json.RawMessage
	if err := decodeDocument([]byte("{\"sub\":\"member\"}\n\t "), &target); err != nil {
		t.Fatal("valid provider document rejected", err)
	}
}

type jwksRoundTripper func(*http.Request) (*http.Response, error)

func (f jwksRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestJWKSWaiterFetchesAfterCallerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := elliptic.P256().Params()
		coordinate := base64.RawURLEncoding.EncodeToString
		document, err := json.Marshal(map[string][]jsonWebKey{"keys": {{
			KeyType: "EC", KeyID: "key", Use: "sig", Alg: "ES256", Curve: "P-256",
			X: coordinate(base.Gx.FillBytes(make([]byte, 32))), Y: coordinate(base.Gy.FillBytes(make([]byte, 32))),
		}}})
		if err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		var requests atomic.Int32
		transport := jwksRoundTripper(func(r *http.Request) (*http.Response, error) {
			if requests.Add(1) == 1 {
				close(started)
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			w := httptest.NewRecorder()
			_, _ = w.Write(document)
			return w.Result(), nil
		})
		cfg := httpclient.DefaultConfig("oauth.waiter")
		cfg.Retry = httpclient.NoRetries()
		outbound, err := httpclient.New(cfg, transport)
		if err != nil {
			t.Fatal(err)
		}
		defer outbound.Close(t.Context())
		keys := newKeySet()
		client := &Client{http: outbound, clock: clock.System{}, provider: Provider{JWKSURL: "https://provider.test/jwks"}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first, waiter := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := keys.lookup(ctx, client, "key", "ES256")
			first <- err
		}()
		select {
		case <-started:
		case err := <-first:
			t.Fatal("fetcher did not reach JWKS", err)
		}
		go func() {
			_, err := keys.lookup(t.Context(), client, "key", "ES256")
			waiter <- err
		}()
		synctest.Wait()
		if len(waiter) != 0 || requests.Load() != 1 {
			t.Fatal("lookup did not wait for the in-flight fetch")
		}
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatal("fetcher lost its own context error", err)
		}
		if err := <-waiter; err != nil || requests.Load() != 2 {
			t.Fatal("waiter did not fetch with its own context", err, requests.Load())
		}
	})
}

func TestRSAKeyMinimumUsesBits(t *testing.T) {
	for _, first := range []byte{1, 0x7f, 0x80, 0xff} {
		modulus := make([]byte, 256)
		modulus[0], modulus[255] = first, 1
		_, accepted := parseKey(jsonWebKey{KeyType: "RSA", N: base64.RawURLEncoding.EncodeToString(modulus), E: "AQAB"})
		if accepted != (first >= 0x80) {
			t.Fatal("incorrect RSA modulus strength", first)
		}
	}
}
