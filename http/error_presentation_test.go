package http

import (
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
)

type ServiceFailure struct {
	Code ErrorCode `json:"code"`
}
type ServiceResult struct {
	Ready bool `json:"ready"`
}

func serviceDescriptor[T any](t *testing.T) contract.JSON[T] {
	t.Helper()
	typ := reflect.TypeFor[T]()
	schema, err := contractmeta.Struct(typ, []reflect.Type{typ}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return contract.DefineJSON[T](schema)
}

func serviceErrorPolicy(t *testing.T, temporary ErrorDeclaration) ErrorPolicy {
	id := IdempotencySource
	return DefineErrorPolicy(DefineErrorShape(serviceDescriptor[ServiceFailure](t)),
		MapFailures(temporary, RateLimited, InternalError, Unavailable, id(idempotency.Capacity), id(idempotency.Unavailable)),
		MapFailures(BadRequest, BadRequest, Conflict, Forbidden, MFARequired, MethodNotAllowed, NotFound, NotAcceptable,
			PayloadTooLarge, PreconditionFailed, RangeNotSatisfiable, RequestTimeout, Unauthenticated, UnsupportedMediaType,
			ValidationFailed, id(idempotency.BadKey), id(idempotency.Mismatch)),
		MapFailures(id(idempotency.InProgress), id(idempotency.InProgress)))
}

func TestStrictOperationWireResponses(t *testing.T) {
	temporary := DefineError("temporarily_unavailable", 429, "Try again later.")
	busy := DefineError("service_busy", 409, "Service is busy.")
	group := DefineScope("/services", "services").WithNoStore().WithErrorPolicy(serviceErrorPolicy(t, temporary))
	result := JSONResponse(200, serviceDescriptor[ServiceResult](t))
	limiter, err := ratelimit.Define("service.quota", keyspace.StringKeys[string](), ratelimit.PerSecond(1)).Bind(rateStore(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	probe := func(id RouteID, path string, options ...EndpointOption) Endpoint[NoPath, NoQuery, NoBody, ServiceResult] {
		return DefineEndpoint(DefineRoute(RouteSpec{ID: id, Method: GET, Access: Public}, StaticPath(path)), EmptyQuery(), EmptyBody(), result, options...)
	}
	ready := func(context.Context, Input[NoPath, NoQuery, NoBody]) (ServiceResult, error) {
		return ServiceResult{Ready: true}, nil
	}
	reject := func(context.Context, Input[NoPath, NoQuery, NoBody]) (ServiceResult, error) {
		return ServiceResult{}, busy
	}
	success := EndpointHeaders(probe("ready", "/ready", Within(group)), func(context.Context, ServiceResult) ([]ResponseHeader, error) {
		return []ResponseHeader{{Name: "Cache-Control", Value: "public"}}, nil
	})
	router, err := NewRouter(
		probe("busy", "/busy", Within(group), Errors(busy)).Handle(reject),
		probe("fail", "/fail", Within(group)).Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (ServiceResult, error) { panic("private") }),
		probe("quota", "/quota", Within(group), Use(RateLimit(limiter, func(*stdhttp.Request) (string, error) { return "jobs", nil }))).Handle(ready),
		success.Handle(ready),
		probe("ordinary", "/ordinary", Errors(busy)).Handle(reject))
	if err != nil {
		t.Fatal(err)
	}
	edgeLimiter, err := ratelimit.Define("service.edge", keyspace.StringKeys[string](), ratelimit.PerSecond(100)).Bind(rateStore(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router, ETags(DefaultETagConfig()), RateLimit(edgeLimiter, func(r *stdhttp.Request) (string, error) {
		if r.Header.Get("X-Key") == "foreign" {
			if _, ok := MatchedRoute(r.Context()); ok {
				t.Error("early selection published a matched route")
			}
			return "", busy
		}
		return "edge", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	gate, err := maintenance.New(maintenance.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	kernel := newHandlerLifetime().wrap(handler, slog.New(slog.NewTextHandler(io.Discard, nil)), DefaultServerConfig())
	server := httptest.NewServer(stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		kernel.ServeHTTP(w, r.WithContext(maintenance.WithContext(r.Context(), gate)))
	}))
	defer server.Close()
	const transient = `{"code":"temporarily_unavailable"}`
	check := func(path string, headers stdhttp.Header, status int, want string) {
		t.Helper()
		req, err := stdhttp.NewRequestWithContext(t.Context(), "GET", server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = headers
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if path == "/ordinary" {
			want = `{"status":409,"error_code":"service_busy","message":"Service is busy.","request_id":"` + res.Header.Get(RequestIDHeader) + `"}` + "\n"
		}
		if res.StatusCode != status || string(body) != want || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: got %d %q %v, want %d %q", path, res.StatusCode, body, res.Header, status, want)
		}
	}
	check("/services/busy", nil, 409, `{"code":"service_busy"}`)
	check("/services/ready", stdhttp.Header{"X-Key": {"foreign"}}, 500, transient)
	check("/services/quota", nil, 200, `{"ready":true}`)
	check("/services/quota", nil, 429, transient)
	check("/services/fail", nil, 500, transient)
	check("/ordinary", nil, 409, "")
	if err := gate.Apply(maintenance.State{Down: true}); err != nil {
		t.Fatal(err)
	}
	check("/services/ready", stdhttp.Header{"Accept": {"text/html"}}, 503, transient)
	if err := gate.Apply(maintenance.State{}); err != nil {
		t.Fatal(err)
	}
	check("/services/ready", stdhttp.Header{"If-None-Match": {"*"}}, 200, `{"ready":true}`)
}
