//go:build !race

package auth_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/allocbudget"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

var authAllocationBudgets = map[string]allocbudget.Budget{
	"guarded_request": {Allocs: 104, Bytes: 6844},
}

type allocationActor struct{ ID int64 }

func (a allocationActor) reference() model.Reference[allocationActor, int64] {
	return model.NewReference[allocationActor]("allocation_actors", a.ID, codec.Signed[int64]())
}
func (a allocationActor) FoundryIdentity() (model.Identity, error) { return a.reference().Identity() }

// Credential verification and the model lookup are map reads, so the counts are
// the framework's own guarded request path.
func TestGuardedRequestAllocations(t *testing.T) {
	actors := map[int64]allocationActor{1: {ID: 1}}
	tokens := map[string]int64{"valid": 1}
	provider := auth.DefineProvider("allocation.actors", (allocationActor{}).reference(), func(_ context.Context, id int64) (value.Optional[allocationActor], error) {
		if actor, ok := actors[id]; ok {
			return value.Set(actor), nil
		}
		return value.Optional[allocationActor]{}, nil
	}, func(context.Context, allocationActor) (bool, error) { return true, nil })
	strategy := auth.DefineStrategy("bearer", func(_ context.Context, credential secret.String) (value.Optional[auth.Proof[allocationActor, int64]], error) {
		id, ok := tokens[credential.Reveal()]
		if !ok {
			return value.Optional[auth.Proof[allocationActor, int64]]{}, nil
		}
		proof, err := auth.NewProof((allocationActor{ID: id}).reference(), auth.Authenticated)
		return value.Set(proof), err
	})
	guard := auth.DefineGuard("allocation.api", provider, strategy)
	registry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration())
	if err != nil {
		t.Fatal(err)
	}
	transport, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential("bearer"))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := foundryhttp.BindGuard(transport, guard)
	if err != nil {
		t.Fatal(err)
	}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "allocation.profile", Method: foundryhttp.GET, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/profile"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))
	router, err := foundryhttp.NewRouter(foundryhttp.Authenticated(endpoint, binding, binding.AnyActor()).Handle(func(context.Context, allocationActor, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/profile", nil)
	request.Header.Set("Authorization", "Bearer valid")
	allocs, bytes := allocbudget.Measure(500, func() {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != 204 {
			t.Fatal(response.Code, response.Body.String())
		}
	})
	allocbudget.Check(t, authAllocationBudgets["guarded_request"], allocs, bytes)
}
