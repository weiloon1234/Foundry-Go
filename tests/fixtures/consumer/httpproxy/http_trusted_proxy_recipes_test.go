package httpproxy

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

// The guide's proxy writes X-Forwarded-For only: a header it passes through
// from the client does not choose the client IP.
func TestProxyRecipeReadsOnlyTheHeaderItsProxyWrites(t *testing.T) {
	t.Parallel()
	var resolved netip.Addr
	handler, err := proxyHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		resolved = clientAddress(r.Context())
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/", nil)
	request.RemoteAddr = "10.20.0.5:1234"
	request.Header.Set("Forwarded", "for=203.0.113.7")
	request.Header.Set("X-Forwarded-For", "198.51.100.8")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if resolved != netip.MustParseAddr("198.51.100.8") {
		t.Fatal("client chose its own address", resolved)
	}
}
