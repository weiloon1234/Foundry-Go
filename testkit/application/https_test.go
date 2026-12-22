package application

import (
	stdhttp "net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	foundrytest "github.com/weiloon1234/Foundry-Go/testkit/http"
)

func TestTLSFrontForwardsAsATrustedProxy(t *testing.T) {
	backend := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		_, _ = w.Write([]byte(strings.Join([]string{r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host"), r.Host}, " ")))
	}))
	t.Cleanup(backend.Close)
	address, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := serveTLS(t, address)
	public, err := url.Parse(client.URL)
	if err != nil || public.Scheme != "https" || len(client.CertificateAuthority()) == 0 {
		t.Fatal("test server is not HTTPS with a certificate", client.URL, err)
	}
	// A derived client keeps the trusted certificate.
	for _, current := range []*foundrytest.Client{client, client.With(t)} {
		response, err := current.Do(t.Context(), current.Get("/"))
		if err != nil {
			t.Fatal(err)
		}
		if text, err := response.Text(); err != nil || text != "https "+public.Host+" "+public.Host {
			t.Fatal("forwarded origin changed", text, err)
		}
	}
	untrusting := foundrytest.Connect(t, client.URL)
	if _, err := untrusting.Do(t.Context(), untrusting.Get("/")); err == nil {
		t.Fatal("test certificate was trusted without being supplied")
	}
}
