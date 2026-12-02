package http

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/webhook"
)

// Identity mappings expose the actual source, including classes that share a status.
func sourceScope(t *testing.T) Scope {
	t.Helper()
	return DefineScope("/strict", "strict").WithNoStore().WithErrorPolicy(identityPolicy[ServiceFailure](t))
}

func identityPolicy[T any](t *testing.T) ErrorPolicy {
	t.Helper()
	var rows []FailureMapping
	for _, d := range errorDefinitions {
		rows = append(rows, MapFailures(d.Code, d.Code))
	}
	for _, d := range idempotencyDefinitions {
		source := IdempotencySource(idempotency.Code(d.Code))
		rows = append(rows, MapFailures(source, source))
	}
	return DefineErrorPolicy(DefineErrorShape(serviceDescriptor[T](t)), rows...)
}

func TestStrictWebhookVerificationAndSecurityHeaders(t *testing.T) {
	config := webhook.DefaultConfig("notifications", webhook.Standard)
	config.MaxBodyBytes = 32
	const body = `{"ready":true}`
	key := []byte(strings.Repeat("k", 32))
	const id, timestamp = "event_1", "1700000000"
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, id+"."+timestamp+"."+body)
	signature := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	var clockFails bool
	verifier, err := webhook.New(config, 17, []secret.String{secret.New("whsec_" + base64.StdEncoding.EncodeToString(key))}, urlClockFunc(func() time.Time {
		if clockFails {
			panic("private clock failure")
		}
		return time.Unix(1700000000, 0)
	}))
	if err != nil {
		t.Fatal(err)
	}
	route := DefineRoute(RouteSpec{ID: "ingest", Method: POST, Access: Public}, StaticPath("/ingest"))
	e := DefineEndpoint(route, EmptyQuery(), JSONBody(serviceDescriptor[ServiceResult](t)), EmptyResponse(204), Within(sourceScope(t)))
	calls := 0
	router, err := NewRouter(e.Handle(func(ctx context.Context, in Input[NoPath, NoQuery, ServiceResult]) (NoContent, error) {
		calls++
		if delivery, ok := verifier.FromContext(ctx); !ok || delivery.Account() != 17 || !in.Body.Ready {
			t.Error("verified delivery and body lost")
		}
		return NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router, SecurityHeaders(DefaultSecurityHeadersConfig()), VerifyWebhook(verifier))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"bad signature", 401, `{"code":"unauthenticated"}`},
		{"oversize", 413, `{"code":"payload_too_large"}`},
		{"read error", 400, `{"code":"bad_request"}`},
		{"expired request", 408, `{"code":"request_timeout"}`},
		{"clock panic", 500, `{"code":"internal_error"}`},
		{"healthy", 204, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/strict/ingest", strings.NewReader(body))
			req.Header.Set("Webhook-Id", id)
			req.Header.Set("Webhook-Timestamp", timestamp)
			req.Header.Set("Webhook-Signature", signature)
			req.Header.Set("Content-Type", "application/json")
			switch tc.name {
			case "bad signature":
				req.Header.Set("Webhook-Signature", "v1,invalid")
			case "oversize":
				req.ContentLength = config.MaxBodyBytes + 1
			case "read error":
				req.Body = io.NopCloser(iotest.ErrReader(errors.New("private read failure")))
			case "expired request":
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			clockFails = tc.name == "clock panic"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			h := w.Result().Header
			if w.Code != tc.status || w.Body.String() != tc.body || h.Get("Cache-Control") != "no-store" || h.Get("X-Frame-Options") != "DENY" ||
				tc.status >= 400 && h.Get("Content-Type") != "application/json" || tc.status == 413 && h.Get("Connection") != "close" {
				t.Fatalf("%d %q %v", w.Code, w.Body.String(), h)
			}
		})
	}
	if calls != 1 {
		t.Fatal("handler calls", calls)
	}
}

func TestStrictCredentialMethodsOriginAndCacheHeaders(t *testing.T) {
	allow := func(context.Context, Input[NoPath, NoQuery, NoBody]) (NoContent, error) { return NoContent{}, nil }
	group := sourceScope(t)
	var routes []RouteRegistration
	for _, m := range []Method{GET, POST} {
		route := DefineRoute(RouteSpec{ID: RouteID("access." + strings.ToLower(string(m))), Method: m, Access: Public}, StaticPath("/access"))
		routes = append(routes, DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(group), Use(CredentialRequests(), CSRF(CSRFConfig{}))).Handle(allow))
	}
	router, err := NewRouter(routes...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, scheme, site string
		status               int
		body                 string
	}{
		{"GET", "https", "", 405, `{"code":"method_not_allowed"}`},
		{"POST", "http", "same-origin", 400, `{"code":"bad_request"}`},
		{"POST", "https", "cross-site", 403, `{"code":"forbidden"}`},
		{"POST", "https", "same-origin", 204, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.scheme+"://app.test/strict/access", nil)
		req.Header.Set("Sec-Fetch-Site", tc.site)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		h := w.Result().Header
		if w.Code != tc.status || w.Body.String() != tc.body || h.Get("Pragma") != "no-cache" || h.Get("Referrer-Policy") != "no-referrer" ||
			h.Get("Cache-Control") != "no-store" || tc.status >= 400 && h.Get("Content-Type") != "application/json" ||
			tc.status == 405 && h.Get("Allow") != "POST" || tc.status == 403 && !strings.Contains(strings.Join(h.Values("Vary"), ","), "Origin") {
			t.Fatalf("%s %s %s: %d %q %v", tc.method, tc.scheme, tc.site, w.Code, w.Body.String(), h)
		}
	}
}

func TestStrictSignedEventStreamFailures(t *testing.T) {
	pause := DefineError("stream_paused", 409, "Stream paused.")
	stream := Signed(ConfigureEndpoint(eventsEndpoint(), Within(sourceScope(t)), Errors(pause)), urlTestSigner(t, testkit.NewClock(urlTestTime)))
	location, err := stream.URL(t.Context(), urlTestOrigin, NoPath{}, NoQuery{}, urlTestTime.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"declared", "missing producer", "producer panic", "healthy"} {
		t.Run(mode, func(t *testing.T) {
			registered := stream.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (Events[StreamEventPayload], error) {
				switch mode {
				case "declared":
					return Events[StreamEventPayload]{}, pause
				case "missing producer":
					return Events[StreamEventPayload]{}, nil
				default:
					return EventsFrom(func(ctx context.Context, sink *EventSink[StreamEventPayload]) error {
						if err := sink.Send(ctx, Event[StreamEventPayload]{ID: "1", Data: StreamEventPayload{Name: "ready"}}); err != nil {
							return err
						}
						if mode == "producer panic" {
							panic("private event failure")
						}
						return nil
					}), nil
				}
			})
			handler := signedTestHandler(t, registered)
			req := httptest.NewRequest("GET", location, nil)
			w := httptest.NewRecorder()
			if mode == "producer panic" {
				expectStrictAbort(t, func() { handler.ServeHTTP(w, req) })
			} else {
				handler.ServeHTTP(w, req)
			}
			status, body, media := 200, "id: 1\ndata: {\"name\":\"ready\"}\n\n", "text/event-stream; charset=utf-8"
			switch mode {
			case "declared":
				status, body, media = 409, `{"code":"stream_paused"}`, "application/json"
			case "missing producer":
				status, body, media = 500, `{"code":"internal_error"}`, "application/json"
			}
			if w.Code != status || w.Body.String() != body || w.Result().Header.Get("Content-Type") != media || w.Result().Header.Get("Cache-Control") != "no-store" || status == 200 && !w.Flushed {
				t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Result().Header)
			}
		})
	}
}
