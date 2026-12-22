package http

import (
	"reflect"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
)

// Keep concrete wire types across the heterogeneous factory boundary. Auth and
// model-binding adapters retain the underlying transport contract; additional
// signing is permitted, but a declared signed transport cannot lose it.
type contributionContract struct {
	presentation      *contributionPresentation
	tableOperation    contract.TableOperationBinding
	hasTableOperation bool
	wire              reflect.Type
	method            Method
	path              string
	access            Access
	signed            bool
	idempotency       idempotency.Definition
}

func (c contributionContract) accepts(actual contributionContract) bool {
	if c.wire == nil || c.signed && !actual.signed {
		return false
	}
	if c.idempotency.Version != 0 && c.idempotency != actual.idempotency {
		return false
	}
	if !c.presentation.equivalent(actual.presentation, c.idempotency.Version != 0, actual.idempotency.Version != 0) {
		return false
	}
	c.presentation, actual.presentation = nil, nil
	c.idempotency, actual.idempotency = idempotency.Definition{}, idempotency.Definition{}
	c.signed, actual.signed = false, false
	return c == actual
}

func routeContributionContract[P any](r Route[P]) contributionContract {
	result := contributionContract{wire: reflect.TypeFor[Route[P]](), method: RouteMethod(r), path: RoutePattern(r), access: r.spec.Access}
	if r.policy != nil || r.noStore {
		result.presentation = &contributionPresentation{policy: r.policy, noStore: r.noStore}
	}
	return result
}
func endpointContributionContract[P, Q, B, R any](e Endpoint[P, Q, B, R]) contributionContract {
	result := routeContributionContract(e.route)
	result.wire = reflect.TypeFor[Endpoint[P, Q, B, R]]()
	if p := result.presentation; p != nil {
		p.limits, p.direct = e.limits.Response, declaredErrors(e.errors, e.translations)
	}
	result.tableOperation, result.hasTableOperation = e.tableOperation, e.hasTableOperation
	return result
}
func signedRouteContributionContract[P any](r SignedRoute[P]) contributionContract {
	result := routeContributionContract(r.route)
	result.signed = true
	return result
}
func signedEndpointContributionContract[P, Q, B, R any](e SignedEndpoint[P, Q, B, R]) contributionContract {
	result := endpointContributionContract(e.endpoint)
	result.signed = true
	return result
}

// The endpoint and policy own these declaration snapshots. Allocating an index
// is only necessary when comparing the direct errors of two strict operations.
type contributionPresentation struct {
	policy  *ErrorPolicy
	noStore bool
	limits  contract.JSONLimits
	direct  []errorDeclaration
}

func (p *contributionPresentation) equivalent(actual *contributionPresentation, idempotent, actualIdempotent bool) bool {
	if p == nil || actual == nil {
		return p == actual
	}
	if p.policy == nil || actual.policy == nil || p.noStore != actual.noStore || p.limits != actual.limits ||
		idempotent != actualIdempotent || p.policy.shape != actual.policy.shape || p.policy.property() != actual.policy.property() {
		return false
	}
	for _, definitions := range [][]ErrorDefinition{errorDefinitions[:], idempotencyDefinitions[:]} {
		for _, source := range definitions {
			if p.policy.targets[source.Code] != actual.policy.targets[source.Code] {
				return false
			}
		}
		if !idempotent {
			break
		}
	}
	if len(p.direct) != len(actual.direct) || len(p.direct) > contractmeta.MaxDeclarations {
		return false
	}
	allow := make(map[ErrorDefinition]bool, len(p.direct))
	for _, direct := range p.direct {
		if direct.details != nil {
			return false
		}
		allow[direct.definition] = true
	}
	for _, direct := range actual.direct {
		if direct.details != nil || !allow[direct.definition] {
			return false
		}
		delete(allow, direct.definition)
	}
	return len(allow) == 0
}

// property returns the policy shape's only property. DefineErrorShape has already
// checked both nodes: the root is a closed object and the only scalar is the
// exact nonnullable ErrorCode. The property (including its presentation) and
// root identity contain all remaining schema differences.
func (p *ErrorPolicy) property() contract.Property {
	for _, t := range p.schema.Types {
		if t.ID == p.shape {
			return t.Properties[0]
		}
	}
	return contract.Property{}
}
