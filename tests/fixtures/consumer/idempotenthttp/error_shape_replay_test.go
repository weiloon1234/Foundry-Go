package idempotenthttp

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"foundry.test/consumer/clientcontracts"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	h "github.com/weiloon1234/Foundry-Go/http"
	idem "github.com/weiloon1234/Foundry-Go/idempotency"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func TestStrictIdempotencyProvenanceAndPersistedReplay(t *testing.T) {
	t.Parallel()
	app := startApp(t, pgtest.Isolate(t), Hooks{}, func(s *application.Settings) {
		s.Features.Idempotency.Config.MaxRetainedPerCaller = 1
	})
	store, err := app.app.Resources().Idempotency()
	if err != nil {
		t.Fatal(err)
	}
	db, err := app.app.Resources().Database()
	if err != nil {
		t.Fatal(err)
	}
	expired := h.DefineError("challenge_expired", 409, "Challenge expired.")
	metadata, err := h.IdempotencyCapacity.Description()
	if err != nil {
		t.Fatal(err)
	}
	equalCapacity := h.DefineError(metadata.Code, metadata.Status, metadata.Message)

	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	type input = h.Input[h.NoPath, h.NoQuery, Submission]
	handle := func(ctx context.Context, tx *database.Tx, in input) (Receipt, error) {
		calls.Add(1)
		switch in.Body.Failure {
		case "expired":
			return Receipt{}, expired.WithCause(idem.Capacity)
		case "equal":
			return Receipt{}, equalCapacity
		case "legacy":
			return Receipt{}, h.IdempotencyCapacity
		case "winner":
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return Receipt{}, ctx.Err()
			}
		}
		order, err := orm.Insert(ctx, tx, Orders.Table,
			orm.Set(Orders.WorkspaceID, 1), orm.Set(Orders.Caller, 1), orm.Set(Orders.Name, in.Body.Name))
		return Receipt{ID: order.ID, Name: order.Name, Score: 1}, err
	}

	// Each independently constructed router reuses the version, codecs and
	// address of the original operation against the same committed store.
	router := func(scope h.Scope, responseBytes int) *h.Router {
		t.Helper()
		limits := h.DefaultEndpointLimits()
		limits.Response.Bytes = responseBytes
		route := h.DefineRoute(h.RouteSpec{ID: "requests.create", Method: h.POST, Access: h.Public}, h.StaticPath("/requests"))
		endpoint := h.DefineEndpoint(route, h.EmptyQuery(), SubmissionBody(), ReceiptResponse(201),
			h.Within(scope), h.Errors(expired), h.Limits(limits))
		op := h.Idempotent(endpoint, store, idem.Definition{ID: "requests.create", Version: 1})
		op = h.IdempotentHeaders(op, func(_ context.Context, receipt Receipt) ([]h.ResponseHeader, error) {
			return []h.ResponseHeader{{Name: "Location", Value: h.HeaderValue("/receipts/" + receipt.ID.String())}}, nil
		})
		built, err := h.NewRouter(op.Handle(func(context.Context, input) (idem.Scope, error) {
			return idem.NewScope("workspace", "service")
		}, handle))
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	send := func(router *h.Router, key, body string) wireResponse {
		req := httptest.NewRequestWithContext(t.Context(), "POST", "/requests", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return wireResponse{status: rec.Code, header: rec.Result().Header, body: rec.Body.Bytes()}
	}
	assertError := func(got wireResponse, status int, code, retry string) {
		t.Helper()
		assertResponse(t, got, status)
		if string(got.body) != `{"code":"`+code+`"}` ||
			got.header.Get("Content-Type") != "application/json" ||
			got.header.Get("Cache-Control") != "no-store" || got.header.Get("Retry-After") != retry {
			t.Fatalf("strict HTTP %d: body %q, headers %v", got.status, got.body, got.header)
		}
	}

	base := h.DefineScope("", "")
	old := router(base, h.DefaultResponseBytes)
	source := h.IdempotencySource
	mappings := []h.FailureMapping{
		h.MapFailures(h.BadRequest, source(idem.BadKey)),
		h.MapFailures(h.Conflict, source(idem.Mismatch)),
		h.MapFailures(source(idem.InProgress), source(idem.InProgress)),
		h.MapFailures(h.RateLimited, source(idem.Capacity)),
		h.MapFailures(h.Unavailable, source(idem.Unavailable)),
	}
	for _, def := range h.ErrorDefinitions() {
		mappings = append(mappings, h.MapFailures(def.Code, def.Code))
	}
	scope := base.WithErrorPolicy(h.DefineErrorPolicy(clientcontracts.ServiceFailureErrorShape(), mappings...)).WithNoStore()
	strict := router(scope, h.DefaultResponseBytes)
	assertError(send(strict, "short", `{"name":"new"}`), 400, "bad_request", "")
	for _, appErr := range []struct {
		failure string
		status  int
		code    string
	}{
		{"expired", 409, "challenge_expired"},
		{"equal", 500, "internal_error"},
		{"legacy", 500, "internal_error"},
	} {
		assertError(send(strict, "failed-submission-0001", `{"name":"new","failure":"`+appErr.failure+`"}`), appErr.status, appErr.code, "")
	}

	const key = "persisted-submission-0001"
	body := `{"name":"` + strings.Repeat("a", 256) + `","failure":"winner"}`
	done := make(chan wireResponse, 1)
	go func() { done <- send(old, key, body) }()
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("legacy transaction did not enter, HTTP %d: %q", got.status, got.body)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	assertError(send(strict, key, body), 409, "idempotency_in_progress", "1")
	unblock()
	original := <-done
	assertResponse(t, original, 201)
	if original.header.Get("Location") == "" || original.header.Get("Cache-Control") == "no-store" {
		t.Fatalf("legacy response headers: %v", original.header)
	}
	replay := func() {
		t.Helper()
		got := send(strict, key, body)
		assertResponse(t, got, 201)
		if !bytes.Equal(got.body, original.body) || got.header.Get("Location") != original.header.Get("Location") ||
			got.header.Get("Content-Type") != original.header.Get("Content-Type") || got.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("replay response changed: %q, %v", got.body, got.header)
		}
	}
	replay()
	assertError(send(strict, key, `{"name":"different"}`), 409, "conflict", "")
	assertError(send(strict, "capacity-submission-0001", `{"name":"another"}`), 429, "rate_limited", "1")
	narrow := router(scope, 64)
	assertError(send(narrow, key, body), 503, "unavailable", "1")
	replay()
	if calls.Load() != 4 || scalar(t, db, `SELECT count(*) FROM idem_orders`) != 1 ||
		scalar(t, db, `SELECT count(*) FROM foundry_idempotency WHERE completed_at IS NOT NULL`) != 1 {
		t.Fatalf("business callback ran %d times, want three rejected calls and one committed order", calls.Load())
	}
}
