// Package authfixture owns the shared loopback identity used by HTTP fixtures.
package authfixture

import (
	"context"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Actor deliberately remains a model identity outside public wire DTOs.
type Actor struct {
	ID     int64
	Tenant string
}

// OrdersCreate and WorkflowWrite are the scopes of the state-changing fixture
// routes; "alice", "bob" and "tenant" carry both, while "readonly" carries none.
var OrdersCreate = auth.DefineAccessScope[Actor]("orders.create")
var WorkflowWrite = auth.DefineAccessScope[Actor]("workflow.write")

func (a Actor) reference() model.Reference[Actor, int64] {
	return model.NewReference[Actor]("idempotent_actors", a.ID, codec.Signed[int64]())
}
func (a Actor) FoundryIdentity() (model.Identity, error) { return a.reference().Identity() }

// Authentication uses fixed loopback test credentials, never deployment secrets.
// extra registers fixture-owned permissions beside the shared guard.
func Authentication(extra ...auth.Registration) (*http.Authentication, auth.Guard[Actor], error) {
	provider := auth.DefineProvider("idempotent_actors", (Actor{}).reference(), func(_ context.Context, id int64) (value.Optional[Actor], error) {
		tenant := "tenant-a"
		if id == 3 {
			tenant = "tenant-b"
		}
		return value.Set(Actor{id, tenant}), nil
	}, func(context.Context, Actor) (bool, error) { return true, nil })
	granted, err := auth.NewAccessScopes(OrdersCreate, WorkflowWrite)
	if err != nil {
		return nil, auth.Guard[Actor]{}, err
	}
	strategy := auth.DefineStrategy("bearer", func(_ context.Context, token secret.String) (value.Optional[auth.Proof[Actor, int64]], error) {
		id := int64(0)
		scopes := granted
		switch token.Reveal() {
		case "alice":
			id = 1
		case "bob":
			id = 2
		case "tenant":
			id = 3
		case "readonly":
			id = 1
			scopes = auth.AccessScopes[Actor]{}
		default:
			return value.Optional[auth.Proof[Actor, int64]]{}, nil
		}
		proof, err := auth.NewScopedProof((Actor{ID: id}).reference(), auth.Authenticated, scopes)
		return value.Set(proof), err
	})
	guard := auth.DefineGuard("idempotent", provider, strategy)
	registry, err := auth.NewRegistry(auth.DefaultConfig(), append([]auth.Registration{guard.Registration()}, extra...)...)
	if err != nil {
		return nil, guard, err
	}
	transport, err := http.NewAuthentication(registry, http.BearerCredential("bearer"))
	return transport, guard, err
}
