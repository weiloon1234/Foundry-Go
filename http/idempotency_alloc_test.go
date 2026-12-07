//go:build !race

package http_test

import (
	"context"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

func TestOrdinaryIdempotentRequestAllocations(t *testing.T) {
	for _, tc := range []struct {
		name               string
		replay             bool
		allocations, bytes int
	}{
		{"fresh", false, 1155, 82105},
		{"replay", true, 825, 62196},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				measureIdempotentRequest(t, tc.replay, tc.allocations, tc.bytes)
			})
		})
	}
}

func measureIdempotentRequest(t *testing.T, replay bool, allocationBudget, byteBudget int) {
	t.Helper()
	cfg := postgres.DefaultConfig()
	cfg.Host, cfg.Database, cfg.User = "127.0.0.1", "allocations", "allocations"
	adapter, err := postgres.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	memory := &allocationStore{Connector: adapter.Connector}
	adapter.Connector = memory
	db, err := database.Open(t.Context(), adapter, cfg.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	store, err := idempotency.New(db, keyspace.Namespace{Application: "review", Environment: "probe"}, idempotency.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	scope, err := idempotency.NewScope("review", "scope")
	if err != nil {
		t.Fatal(err)
	}
	ep := h.DefineEndpoint(refreshRoute("submit", "/submit"), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	calls := 0
	router := newAuthRouter(t, h.Idempotent(ep, store, idempotency.Definition{ID: "review.submit", Version: 1}).Handle(func(context.Context, authInput) (idempotency.Scope, error) { return scope, nil }, func(context.Context, *database.Tx, authInput) (h.NoContent, error) {
		calls++
		return h.NoContent{}, nil
	}))
	req := httptest.NewRequest("POST", "/submit", nil)
	req.Header.Set("Idempotency-Key", "ordinary-submit-probe-key")
	send := func() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatalf("response %d %q", w.Code, w.Body)
		}
	}
	memory.committed = nil
	if replay {
		send()
	}
	for range 20 {
		if !replay {
			memory.committed = nil
		}
		send()
		synctest.Wait()
	}
	beforeCalls, beforeCommits, beforeClaims, beforeRestores, beforeCompletions := calls, memory.commits, memory.claims, memory.restores, memory.completions
	const runs = 256
	allocs, bytes := requestAllocations(runs, func() {
		if !replay {
			memory.committed = nil
		}
		send()
		synctest.Wait()
	})
	// AllocsPerRun makes one extra warm-up request.
	wantExecutions, wantRestores := runs+1, 0
	if replay {
		wantExecutions, wantRestores = 0, runs+1
	}
	if calls-beforeCalls != wantExecutions || memory.completions-beforeCompletions != wantExecutions || memory.restores-beforeRestores != wantRestores || memory.commits-beforeCommits != runs+1 || memory.claims-beforeClaims != runs+1 {
		t.Fatalf("calls %d, completions %d, restores %d, commits %d, claims %d", calls-beforeCalls, memory.completions-beforeCompletions, memory.restores-beforeRestores, memory.commits-beforeCommits, memory.claims-beforeClaims)
	}
	t.Logf("%.0f allocations, %.1f bytes/request", allocs, bytes)
	checkRequestBytes(t, bytes, byteBudget)
	if allocs > float64(allocationBudget) {
		t.Fatalf("%.0f allocations, main budget %d", allocs, allocationBudget)
	}
}
