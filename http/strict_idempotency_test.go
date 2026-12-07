package http

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"
)

func TestStrictIdempotencyInventoryAndOrdinaryVariables(t *testing.T) {
	original := IdempotencyBadKey
	IdempotencyBadKey = DefineError("legacy_invalid_key", 422, "Invalid submission.")
	defer func() { IdempotencyBadKey = original }()
	store := declarationStore(t)
	base := DefineEndpoint(DefineRoute(RouteSpec{ID: "submit", Method: POST, Access: Public}, StaticPath("/submit")), EmptyQuery(), EmptyBody(), EmptyResponse(204))
	handler := func(context.Context, *database.Tx, downloadRequest) (NoContent, error) {
		t.Fatal("key rejection executed business handler")
		return NoContent{}, nil
	}
	scope := func(context.Context, downloadRequest) (idempotency.Scope, error) {
		return idempotency.NewScope("jobs", "work")
	}
	for _, strict := range []bool{false, true} {
		ep := base
		if strict {
			ep = ConfigureEndpoint(ep, Within(admissionScope(t)))
		}
		registration := Idempotent(ep, store, idempotency.Definition{ID: "jobs.submit", Version: 1}).Handle(scope, handler)
		r, err := NewRouter(registration)
		if err != nil {
			t.Fatal(err)
		}
		var chain stdhttp.Handler = r
		for range 4 {
			chain, err = ApplyMiddleware(chain, SecurityHeaders(DefaultSecurityHeadersConfig()))
			if err != nil {
				t.Fatal(err)
			}
		}
		path, status, code := "/submit", 422, IdempotencyBadKey.definition.Code
		if strict {
			path, status, code = "/strict/submit", 400, ErrorCode(idempotency.BadKey)
		}
		var found bool
		for _, d := range r.Endpoints()[0].Errors {
			if d.Code == code && d.Status == status {
				found = true
			}
		}
		if !found {
			t.Fatalf("strict=%t: missing %s in operation errors", strict, code)
		}
		w := httptest.NewRecorder()
		chain.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
		if w.Code != status {
			t.Fatal(w.Code, w.Body)
		}
		if strict {
			if w.Body.String() != `{"code":"bad_request"}` {
				t.Fatal(w.Body)
			}
		} else if got := decodeFailure(t, w); got.Code != code {
			t.Fatal(got)
		}
	}
}

func TestIdempotentMiddlewareAdmissionAtEveryDepth(t *testing.T) {
	store := declarationStore(t)
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
	if err != nil {
		t.Fatal(err)
	}
	pool := claimedUploadTestPool(t, 1, DefaultEndpointLimits().Multipart.Bytes)
	upload := admittedEndpoint(t, pool).Handle(func(context.Context, multipartRequestInput) (NoContent, error) { return NoContent{}, nil })
	for _, tc := range []struct {
		name                   string
		strict, replay, upload bool
	}{
		{name: "ordinary"},
		{name: "idempotent", replay: true},
		{name: "strict", strict: true},
		{name: "strict_idempotent", strict: true, replay: true},
		{name: "mixed_upload_idempotent", replay: true, upload: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := DefineEndpoint(DefineRoute(RouteSpec{ID: "submit", Method: POST, Access: Public}, StaticPath("/submit")), EmptyQuery(), EmptyBody(), EmptyResponse(204))
			if tc.strict {
				endpoint = ConfigureEndpoint(endpoint, Within(admissionScope(t)))
			}
			registration := endpoint.Handle(func(context.Context, downloadRequest) (NoContent, error) { return NoContent{}, nil })
			if tc.replay {
				registration = Idempotent(endpoint, store, idempotency.Definition{ID: "jobs.submit", Version: 1}).Handle(
					func(context.Context, downloadRequest) (idempotency.Scope, error) {
						return idempotency.NewScope("jobs", "work")
					},
					func(context.Context, *database.Tx, downloadRequest) (NoContent, error) { return NoContent{}, nil })
			}
			registrations := []RouteRegistration{registration}
			if tc.upload {
				registrations = append(registrations, upload)
			}
			router, err := NewRouter(registrations...)
			if err != nil {
				t.Fatal(err)
			}
			for _, layers := range []struct {
				name       string
				middleware []Middleware
			}{{"empty", nil}, {"security_headers", []Middleware{SecurityHeaders(DefaultSecurityHeadersConfig())}}} {
				t.Run(layers.name, func(t *testing.T) {
					checkIdempotentMiddlewareDepths(t, router, layers.middleware, detector, tc.strict, tc.replay)
				})
			}
		})
	}
}

func checkIdempotentMiddlewareDepths(t *testing.T, router *Router, layers []Middleware, detector *database.StatementDetector, strict, replay bool) {
	t.Helper()
	var builds int
	pass := DefineMiddleware("actual_passthrough", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		builds++
		return next, nil
	})
	cookie := auditedMiddleware("test.issue_cookie", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		builds++
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			stdhttp.SetCookie(w, &stdhttp.Cookie{Name: "issued", Value: "new"})
			next.ServeHTTP(w, r)
		}), nil
	})
	for depth, chain := 0, stdhttp.Handler(router); ; depth++ {
		if routeBodyCeiling(chain) != routeBodyCeiling(router) || !slices.Equal(uploadPools(chain), uploadPools(router)) || len(captureRouteInventory(chain)) != len(router.Routes()) {
			t.Fatalf("depth %d lost route or upload metadata", depth)
		}
		if len(uploadPools(router)) > 0 {
			req := httptest.NewRequest("POST", "/uploads", nil)
			if selector := selectUpload(chain); selector == nil || selector(req) != router.uploadRoute(req) {
				t.Fatalf("depth %d lost the upload selector", depth)
			}
		}
		for _, probe := range []struct {
			middleware                         Middleware
			presentationRefusal, replayRefusal bool
			tracksBuild                        bool
		}{
			{pass, strict, replay, true},
			{pass.PreservesIdempotentResponses(), strict, false, true},
			{cookie, false, replay, true},
			{SecurityHeaders(DefaultSecurityHeadersConfig()), false, false, false},
			{StatementDetector(detector, slog.Default()), false, false, false},
		} {
			item := probe.middleware
			builds = 0
			_, err := ApplyMiddleware(chain, item)
			var want string
			switch {
			case probe.presentationRefusal:
				want = "operation strict.submit: incompatible middleware " + string(item.ID())
			case probe.replayRefusal:
				want = "middleware has no idempotent-response contract: " + string(item.ID()) + ". If this wrapper preserves idempotent responses, mark it with PreservesIdempotentResponses()"
			}
			if want != "" {
				if !errors.Is(err, fault.Invalid) || err.Error() != "invalid: "+want || builds != 0 {
					t.Fatalf("depth %d, middleware %s, marked %t: got %v and %d builds, want %q before construction", depth, item.ID(), item.idempotent, err, builds, want)
				}
			} else if err != nil || (probe.tracksBuild && builds != 1) {
				t.Fatalf("depth %d, middleware %s, marked %t: got %v and %d builds", depth, item.ID(), item.idempotent, err, builds)
			}
		}
		if depth == 4 {
			return
		}
		var err error
		chain, err = ApplyMiddleware(chain, layers...)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestStrictIdempotencySourceRequiresRequestProvenance(t *testing.T) {
	store := declarationStore(t)
	busy := DefineError("queue_busy", 409, "Busy.")
	ep := DefineEndpoint(DefineRoute(RouteSpec{ID: "submit", Method: POST, Access: Public}, StaticPath("/submit")), EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(admissionScope(t)), Errors(busy))
	registration := Idempotent(ep, store, idempotency.Definition{ID: "jobs.submit", Version: 1}).Handle(
		func(context.Context, downloadRequest) (idempotency.Scope, error) {
			return idempotency.NewScope("jobs", "work")
		},
		func(context.Context, *database.Tx, downloadRequest) (NoContent, error) { return NoContent{}, nil })
	router, err := NewRouter(registration)
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("private")
	for _, tc := range []struct {
		source      idempotency.Code
		status      int
		body, retry string
	}{
		{idempotency.BadKey, 400, `{"code":"bad_request"}`, ""},
		{idempotency.Mismatch, 409, `{"code":"bad_request"}`, ""},
		{idempotency.InProgress, 409, `{"code":"idempotency_in_progress"}`, "2"},
		{idempotency.Capacity, 429, strictUnavailableBody, "2"},
		{idempotency.Unavailable, 503, strictUnavailableBody, "2"},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/strict/submit", nil)
		w := router.presentationWriter(rec, r)
		err := certifiedFailure(writerPresentation(w), tc.source, cause, 2*time.Second)
		if !errors.Is(err, cause) {
			t.Fatal("lost cause", tc.source)
		}
		writeRoutingError(w, r, err)
		if rec.Code != tc.status || rec.Body.String() != tc.body || rec.Header().Get("Retry-After") != tc.retry {
			t.Fatal(tc.source, rec.Code, rec.Body, rec.Header())
		}
		foreign := httptest.NewRecorder()
		fr := httptest.NewRequest("POST", "/strict/submit", nil)
		fw := router.presentationWriter(foreign, fr)
		writeRoutingError(fw, fr, err)
		if foreign.Code != 500 || foreign.Body.String() != strictUnavailableBody || foreign.Header().Get("Retry-After") != "" {
			t.Fatal("foreign outcome", foreign)
		}
	}
	for _, tc := range []struct {
		failure error
		status  int
		body    string
	}{
		{busy.WithCause(idempotency.Capacity), 409, `{"code":"queue_busy"}`},
		{IdempotencyCapacity, 500, strictUnavailableBody},
		{DefineError(ErrorCode(idempotency.Capacity), 429, IdempotencyCapacity.definition.Message), 500, strictUnavailableBody},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(stdhttp.MethodPost, "/strict/submit", nil)
		w := router.presentationWriter(rec, r)
		writeRoutingError(w, r, tc.failure)
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatal(rec.Code, rec.Body)
		}
	}
}
