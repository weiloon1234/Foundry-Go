package clientcontracts_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"foundry.test/consumer/clientcontracts"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/foundation"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/ratelimit/memory"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/value"
)

func workFixture(t *testing.T) (*application.App, *h.Router) {
	t.Helper()
	backend, err := memory.New(128, testkit.NewClock(time.Unix(1_800_000_000, 0)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	store, err := ratelimit.NewStore(backend, ratelimit.DefaultConfig(keyspace.Namespace{Application: "work", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	settings := application.DefaultSettings()
	settings.HTTP.Server.Address = "127.0.0.1:0"
	proxy := h.TrustedProxyConfig{Proxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Headers: []h.ProxyHeader{h.XForwardedForHeader()}}
	// Only the independent fixture issues these two sample invitations.
	verify := func(_ context.Context, invitation secret.String) (value.Optional[string], error) {
		switch invitation.Reveal() {
		case "sample-build":
			return value.Set("build"), nil
		case "sample-review":
			return value.Set("review"), nil
		default:
			return value.Optional[string]{}, nil
		}
	}
	app, err := clientcontracts.WorkApplication(t.Context(), settings, proxy, store, verify)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	router, err := foundation.Resolve(app.Services(), application.RouterKey)
	if err != nil {
		t.Fatal(err)
	}
	return app, router
}

func TestConfiguredWorkRequests(t *testing.T) {
	_, router := workFixture(t)
	if len(router.Endpoints()) != 8 {
		t.Fatalf("expected seven work operations and the queue probe, got %d", len(router.Endpoints()))
	}
	for _, op := range router.Endpoints() {
		if op.Route.ID == "work.queues.probe" {
			continue
		}
		headerCount := 1
		if strings.HasPrefix(string(op.Route.ID), "work.applications.") {
			headerCount = 2
		}
		if op.Route.Access != h.Public || len(op.Headers) != headerCount || op.Headers[headerCount-1].Name != "X-Work-Purpose" ||
			op.Route.MaxBodyBytes != 4<<10 && op.Route.MaxBodyBytes != 64<<10 {
			t.Fatalf("unexpected endpoint contract for %s", op.Route.ID)
		}
		if strings.HasPrefix(string(op.Route.ID), "work.service.") && (op.Limits.Response.Bytes != 16_384 || op.Limits.Response.Depth != 31) {
			t.Fatalf("unbounded service response on %s", op.Route.ID)
		}
	}

	call := func(path, purpose, body string) *httptest.ResponseRecorder {
		return sendWork(router, path, purpose, body, "sample-"+purpose)
	}
	expect := func(w *httptest.ResponseRecorder, status int, body string) {
		t.Helper()
		if w.Code != status || w.Body.String() != body || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d %q %v", w.Code, w.Body.String(), w.Header())
		}
	}

	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 9)
	var wait sync.WaitGroup
	for i := range 9 {
		wait.Go(func() {
			<-start
			results <- call("service/reservations", "build", strconv.Quote("job-"+strconv.Itoa(i)))
		})
	}
	close(start)
	wait.Wait()
	close(results)
	success, denied := 0, 0
	for w := range results {
		switch w.Code {
		case 200:
			expect(w, 200, `{"ready":true}`)
			success++
		case 429:
			expect(w, 429, `{"code":"temporarily_unavailable"}`)
			denied++
		default:
			t.Fatalf("reservation returned %d %s", w.Code, w.Body.String())
		}
	}
	if success != 8 || denied != 1 {
		t.Fatal("reservation quota", success, denied)
	}
	expect(call("service/reservations", "review", `"separate"`), 200, `{"ready":true}`)
	expect(call("service/reports", "review", `"separate"`), 200, `{"ready":false}`)
	expect(call("service/releases", "review", `"separate"`), 409, `{"code":"approval_required"}`)
	expect(call("applications", "review", `"separate"`), 200, `{"ready":true}`)
	expect(call("applications/status", "review", `"separate"`), 200, `{"ready":true}`)
	expect(call("service/releases", "review", `"separate"`), 200, `{"ready":true}`)
	expect(call("service/reports", "review", `"separate"`), 409, `{"code":"reservation_unknown"}`)
	expect(call("service/reservations", "build", strconv.Quote(strings.Repeat("x", 4096))), 413, `{"code":"too_large"}`)
	expect(call("service/reservations", "build", "{"), 400, `{"code":"invalid_request"}`)
	expect(call("service/reservations", "build", `""`), 422, `{"code":"invalid_request"}`)
	ordinary := call("applications/start", "build", `"ninth"`)
	var envelope h.ErrorResponse
	if err := json.Unmarshal(ordinary.Body.Bytes(), &envelope); err != nil || ordinary.Code != 429 || envelope.Code != h.RateLimited ||
		ordinary.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("ordinary business quota", ordinary.Code, ordinary.Body.String(), err)
	}
	for range 32 {
		expect(call("service/approvals", "review", `"missing"`), 409, `{"code":"reservation_unknown"}`)
	}
	ipDenial := call("service/approvals", "review", `"missing"`)
	expect(ipDenial, 429, `{"code":"temporarily_unavailable"}`)
	if ipDenial.Header().Get("Retry-After") == "" {
		t.Fatal("IP limit lost its retry hint")
	}
}

func sendWork(router *h.Router, path, purpose, body, invitation string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/api/work/v1/"+path, strings.NewReader(body))
	request.Header.Set("X-Work-Purpose", purpose)
	request.Header.Set("Content-Type", "application/json")
	if invitation != "" {
		request.Header.Set("X-Work-Invitation", invitation)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestWorkApplicationDirectFailures(t *testing.T) {
	_, router := workFixture(t)
	strict := func(path, purpose, name string, status int, code string) {
		t.Helper()
		w := sendWork(router, "service/"+path, purpose, strconv.Quote(name), "")
		body := `{"ready":true}`
		if code != "" {
			body = `{"code":"` + code + `"}`
		}
		if w.Code != status || w.Body.String() != body || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: got %d %s", path, w.Code, w.Body.String())
		}
	}
	strict("reservations", "unknown", "report", 403, "not_authorized")
	strict("reservations", "external-review", "report", 200, "")
	strict("approvals", "external-review", "report", 403, "approval_denied")
	strict("reservations", "external-review", "report", 409, "reservation_conflict")
	strict("reservations", "build", "report", 409, "purpose_mismatch")
	strict("reservations", "review", "summary", 200, "")
	strict("releases", "review", "summary", 409, "approval_required")
	strict("approvals", "review", "summary", 200, "")
	strict("approvals", "review", "summary", 409, "already_approved")
	strict("reports", "review", "missing", 409, "reservation_unknown")

	for _, tc := range []struct {
		path       string
		invitation string
		name       string
		status     int
		code       h.ErrorCode
	}{
		{"applications/start", "", "task", 401, "invitation_required"},
		{"applications/start", "absent", "task", 401, "invitation_invalid"},
		{"applications/start", "sample-build", "task", 403, "purpose_unavailable"},
		{"applications/start", "sample-review", strings.Repeat("x", 129), 422, "name_too_long"},
		{"applications/start", "sample-review", "../task", 422, "name_invalid"},
		{"applications", "sample-review", "summary", 409, "application_exists"},
		{"applications/status", "sample-review", "missing", 409, "reservation_unknown"},
	} {
		w := sendWork(router, tc.path, "review", strconv.Quote(tc.name), tc.invitation)
		var response h.ErrorResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Code != tc.code || response.Status != tc.status ||
			w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: got %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestAdmittedFailureRateHeadersMatchOpenAPI(t *testing.T) {
	_, router := workFixture(t)
	w := sendWork(router, "service/approvals", "review", "{", "")
	if w.Code != 400 || w.Body.String() != `{"code":"invalid_request"}` || w.Header().Get("X-RateLimit-Limit") != "32" ||
		w.Header().Get("X-RateLimit-Remaining") != "31" || w.Header().Get("X-RateLimit-Reset") == "" {
		t.Fatal(w.Code, w.Body, w.Header())
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := openapi.Render(source, openapi.Options{Title: "Work", APIVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Headers map[string]struct {
					Required bool
					Schema   struct{ Type string }
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	headers := doc.Paths["/api/work/v1/service/approvals"]["post"].Responses["400"].Headers
	for _, name := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset"} {
		if h, ok := headers[name]; !ok || h.Required || h.Schema.Type != "integer" {
			t.Fatalf("OpenAPI 400 header %s: %+v", name, h)
		}
	}
}
