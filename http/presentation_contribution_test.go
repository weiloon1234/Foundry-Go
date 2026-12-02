package http

import (
	"context"
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
)

func TestStrictContributionComparesEffectivePresentation(t *testing.T) {
	type endpoint = Endpoint[NoPath, NoQuery, NoBody, NoContent]
	busy := DefineError("busy", 409, "Busy.")
	locked := DefineError("locked", 403, "Locked.")
	later := DefineError("later", 429, "Try later.")
	makeEndpoint := func(policy ErrorPolicy, noStore bool, limits EndpointLimits, declarations ...ErrorDeclarationOption) endpoint {
		scope := DefineScope("/api", "api").WithErrorPolicy(policy)
		if noStore {
			scope = scope.WithNoStore()
		}
		child := DefineScope("", "").Within(scope)
		return DefineEndpoint(DefineRoute(RouteSpec{ID: "operation", Method: POST, Access: Public}, StaticPath("/operation")),
			EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(child), Limits(limits), Errors(declarations...))
	}
	limits := DefaultEndpointLimits()
	limits.Response.Bytes = 64
	larger := limits
	larger.Response.Bytes++
	policy := serviceErrorPolicy(t, later)
	promised := makeEndpoint(policy, true, limits, busy, locked)
	for _, test := range []struct {
		name   string
		actual endpoint
		valid  bool
	}{
		{"separate equivalent declarations", makeEndpoint(serviceErrorPolicy(t, DefineError("later", 429, "Try later.")), true, limits, locked, DefineError("busy", 409, "Busy.")), true},
		{"dropped no store", makeEndpoint(policy, false, limits, busy, locked), false},
		{"increased limit", makeEndpoint(policy, true, larger, busy, locked), false},
		{"changed direct definition", makeEndpoint(policy, true, limits, DefineError("busy", 409, "Other."), locked), false},
		{"changed mapping target", makeEndpoint(serviceErrorPolicy(t, DefineError("later", 429, "Different.")), true, limits, busy, locked), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := foundation.NewKey[*Router]("contributed.router")
			_, err := foundation.NewBuilder().Register(foundation.Module{Name: "routes", OnRegister: func(r *foundation.Registrar) error {
				if err := RegisterRouter(r, key); err != nil {
					return err
				}
				return RegisterEndpoint(r, key, promised, func(foundation.Resolver) (RouteRegistration, error) {
					return test.actual.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (NoContent, error) { return NoContent{}, nil }), nil
				})
			}}).Build(t.Context())
			if test.valid && err != nil || !test.valid && !errors.Is(err, fault.Invalid) {
				t.Fatal(err)
			}
		})
	}
}
