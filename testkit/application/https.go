package application

import (
	"encoding/pem"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/testkit"
	foundrytest "github.com/weiloon1234/Foundry-Go/testkit/http"
)

// RunHTTPS runs the HTTP kernel of app as RunHTTP does, puts a test TLS server
// in front of it and returns a client that trusts that server's certificate, so
// credential routes and Secure cookies can be exercised. The front server
// forwards from loopback with X-Forwarded-For, X-Forwarded-Host and
// X-Forwarded-Proto, as a TLS-terminating proxy does. The application must trust
// it: register http.TrustedProxy for 127.0.0.0/8 with
// http.XForwardedForHeader() and http.XForwardedOriginHeaders(); without that
// it still sees cleartext. The client's URL is the https base URL, and its
// CertificateAuthority method gives another client the certificate.
// Example: client := appstest.RunHTTPS(t, app).
func RunHTTPS(t testing.TB, app *application.App) *foundrytest.Client {
	t.Helper()
	backend, err := url.Parse(RunHTTP(t, app))
	if err != nil {
		t.Fatalf("parse test HTTP address: %v", err)
	}
	return serveTLS(t, backend)
}

// serveTLS owns the TLS front server and its connections to backend.
func serveTLS(t testing.TB, backend *url.URL) *foundrytest.Client {
	t.Helper()
	transport := &stdhttp.Transport{}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		ErrorLog:  slog.NewLogLogger(testkit.LogHandler(t), slog.LevelError),
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(backend)
			request.Out.Host = request.In.Host
			request.SetXForwarded()
		},
	}
	server := httptest.NewUnstartedServer(proxy)
	server.Config.ErrorLog = proxy.ErrorLog
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
		transport.CloseIdleConnections()
	})
	server.StartTLS()
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return foundrytest.Connect(t, server.URL, foundrytest.WithCertificateAuthority(certificate))
}
