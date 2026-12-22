package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/testcall"
)

// ClientEndpoint gives the typed test client (testkit/http.Call) this endpoint.
// Its argument type is internal to the framework.
func (e Endpoint[P, Q, B, R]) ClientEndpoint(testcall.Seal) Endpoint[P, Q, B, R] { return e }

// ClientEndpoint gives the typed test client (testkit/http.Call) the endpoint
// behind the guard. Authentication still runs on the server: send the credential
// with the client. Its argument type is internal to the framework.
func (e AuthenticatedEndpoint[P, Q, B, M, R]) ClientEndpoint(testcall.Seal) Endpoint[P, Q, B, R] {
	return e.endpoint
}

// FoundryClientCall builds the typed test client's plan from an endpoint's
// descriptors. It is a function, not an endpoint method, so only tests compile
// it for their endpoint types.
func FoundryClientCall[P, Q, B, R any](seal testcall.Seal, e Endpoint[P, Q, B, R]) (testcall.Plan[P, Q, B, R], error) {
	if !seal.Valid() {
		return testcall.Plan[P, Q, B, R]{}, safeerror.NewFault(fault.Invalid, "typed endpoint call requires the framework seal")
	}
	if err := ValidateEndpoint(e); err != nil {
		return testcall.Plan[P, Q, B, R]{}, err
	}
	refuse := func(reason string) (testcall.Plan[P, Q, B, R], error) {
		return testcall.Plan[P, Q, B, R]{}, safeerror.NewFault(fault.Invalid, "endpoint "+string(RouteIDOf(e.route))+" cannot be called as a typed endpoint: "+reason+"; send it with the client instead")
	}
	if e.body.kind != payloadJSON && e.body.kind != payloadEmpty {
		return refuse("its request body is not JSON or empty")
	}
	if e.response.kind != payloadJSON && e.response.kind != payloadEmpty {
		return refuse("its response is not JSON or empty")
	}
	method := RouteMethod(e.route)
	if method == HEAD {
		return refuse("a HEAD response has no body")
	}
	statuses := []int{e.response.status}
	if len(e.response.statuses) != 0 {
		statuses = append([]int(nil), e.response.statuses...)
	}
	plan := testcall.Plan[P, Q, B, R]{
		Statuses: statuses,
		Encode: func(ctx context.Context, path P, query Q, body B) (testcall.Request, error) {
			location, err := e.URL(ctx, path, query)
			if err != nil {
				return testcall.Request{}, err
			}
			request := testcall.Request{Method: string(method), Location: location}
			if len(e.query.headerFields) != 0 {
				request.Headers, err = EncodeRequestHeaders(e.query, ctx, query, e.limits.Headers)
				if err != nil {
					return testcall.Request{}, err
				}
			}
			if e.body.kind == payloadJSON {
				request.Body, err = e.body.encodeJSON(ctx, body, e.limits.Body)
				if err != nil {
					return testcall.Request{}, err
				}
			}
			return request, nil
		},
	}
	switch {
	case e.response.kind == payloadEmpty:
		plan.Decode = func(_ context.Context, _ int, data []byte) (R, error) {
			var none R
			if len(data) != 0 {
				return none, safeerror.NewFault(fault.Invalid, "empty response contract received a body")
			}
			return none, nil
		}
	case e.response.decodeStatus != nil:
		plan.Decode = func(ctx context.Context, status int, data []byte) (R, error) {
			return e.response.decodeStatus(ctx, status, data, e.limits.Response)
		}
	case e.response.decodeJSON != nil:
		plan.Decode = func(ctx context.Context, _ int, data []byte) (R, error) {
			return e.response.decodeJSON(ctx, data, e.limits.Response)
		}
	default:
		plan.Undecodable = "endpoint " + string(RouteIDOf(e.route)) + " delivers credentials, which have no typed decoder; send the request with the client and read its body"
	}
	return plan, nil
}
