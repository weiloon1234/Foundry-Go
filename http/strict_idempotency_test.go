package http

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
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
		detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
		if err != nil {
			t.Fatal(err)
		}
		issuesCookie := auditedMiddleware("test.issue_cookie", func(next stdhttp.Handler) (stdhttp.Handler, error) {
			return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				stdhttp.SetCookie(w, &stdhttp.Cookie{Name: "issued", Value: "new"})
				next.ServeHTTP(w, r)
			}), nil
		})
		var chain stdhttp.Handler = r
		var detected stdhttp.Handler
		for depth := range 4 {
			if _, err := ApplyMiddleware(chain, issuesCookie); err == nil || !strings.Contains(err.Error(), "no idempotent-response contract") {
				t.Fatalf("strict=%t depth=%d: cookie issuer registration: %v", strict, depth, err)
			}
			detected, err = ApplyMiddleware(chain, StatementDetector(detector, slog.Default()))
			if err != nil {
				t.Fatal(err)
			}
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
		detected.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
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
		w, r := router.withPresentation(rec, httptest.NewRequest("POST", "/strict/submit", nil))
		err := certifiedFailure(r.Context(), tc.source, cause, 2*time.Second)
		if !errors.Is(err, cause) {
			t.Fatal("lost cause", tc.source)
		}
		writeRoutingError(w, r, err)
		if rec.Code != tc.status || rec.Body.String() != tc.body || rec.Header().Get("Retry-After") != tc.retry {
			t.Fatal(tc.source, rec.Code, rec.Body, rec.Header())
		}
		foreign := httptest.NewRecorder()
		fw, fr := router.withPresentation(foreign, httptest.NewRequest("POST", "/strict/submit", nil))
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
		w, r := router.withPresentation(rec, httptest.NewRequest(stdhttp.MethodPost, "/strict/submit", nil))
		writeRoutingError(w, r, tc.failure)
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatal(rec.Code, rec.Body)
		}
	}
}
