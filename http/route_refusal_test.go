package http_test

import (
	"context"
	"errors"
	stdhttp "net/http"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/modelbinding"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/value"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type refusalInput string

// A project has many routes, so a refused declaration has to say which one it is, once.
func TestRefusedRouteDeclarationNamesTheRoute(t *testing.T) {
	body := h.JSONBody(contract.StringJSON[refusalInput]())
	readWithBody := func(options ...h.EndpointOption) h.Endpoint[h.NoPath, h.NoQuery, refusalInput, h.NoContent] {
		return h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "countries.update", Method: h.GET, Access: h.Public}, h.StaticPath("/countries")), h.EmptyQuery(), body, h.EmptyResponse(204), options...)
	}
	handler := func(context.Context, h.Input[h.NoPath, h.NoQuery, refusalInput]) (h.NoContent, error) {
		return h.NoContent{}, nil
	}
	const refusal = "invalid: typed GET and HEAD endpoints require an empty request body"
	raw := h.DefineRoute(h.RouteSpec{ID: "files.show", Method: h.GET, Access: h.Guarded}, h.StaticPath("/files"))
	for _, test := range []struct {
		name  string
		route h.RouteRegistration
		want  string
	}{
		{"endpoint", readWithBody().Handle(handler), "GET /countries (countries.update): " + refusal},
		{"endpoint in a scope", readWithBody(h.Within(h.DefineScope("/admin", "admin"))).Handle(handler), "GET /admin/countries (admin.countries.update): " + refusal},
		{"signed endpoint", h.Signed(readWithBody(), h.URLSigner{}).Handle(handler), "GET /countries (countries.update): " + refusal},
		{"no handler", readWithBody().Handle(nil), "GET /countries (countries.update): invalid: endpoint requires a handler"},
		{"raw route", h.HandleRaw(raw, func(stdhttp.ResponseWriter, *stdhttp.Request, h.NoPath) {}), "GET /files (files.show): invalid: guarded route requires a typed authentication adapter"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := h.NewRouter(test.route)
			if err == nil || err.Error() != test.want || !errors.Is(err, fault.Invalid) {
				t.Fatalf("got  %v\nwant %s", err, test.want)
			}
		})
	}
	// Only the router can see these mistakes: each declaration alone is right.
	accepted := func(id h.RouteID, status int, options ...h.EndpointOption) h.RouteRegistration {
		route := h.DefineRoute(h.RouteSpec{ID: id, Method: h.PUT, Access: h.Public}, h.StaticPath("/"+string(id)))
		return h.DefineEndpoint(route, h.EmptyQuery(), body, h.EmptyResponse(204), append(options, h.Errors(h.DefineError("taken", status, "Taken.")))...).Handle(handler)
	}
	empty := h.DefineMiddleware("empty", func(stdhttp.Handler) (stdhttp.Handler, error) { return nil, nil })
	for _, test := range []struct {
		name  string
		route h.RouteRegistration
		want  string
	}{
		{"error code with another meaning", accepted("b", 410), "PUT /b (b): conflict: HTTP error code has conflicting declarations"},
		{"middleware without a handler", accepted("b", 409, h.Use(empty)), "PUT /b (b): invalid: HTTP middleware returned an empty handler: empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := h.NewRouter(accepted("a", 409), test.route); err == nil || err.Error() != test.want {
				t.Fatalf("got  %v\nwant %s", err, test.want)
			}
		})
	}
	t.Run("in an application", func(t *testing.T) {
		key := foundation.NewKey[*h.Router]("app.router")
		_, err := foundation.NewBuilder().Register(foundation.Module{Name: "app.http", OnRegister: func(r *foundation.Registrar) error {
			return h.RegisterRouterWithRoutes(r, key, func(foundation.Resolver) ([]h.RouteRegistration, error) {
				return []h.RouteRegistration{readWithBody().Handle(handler)}, nil
			})
		}}).Build(t.Context())
		if want := "construct service app.router: GET /countries (countries.update): " + refusal; err == nil || err.Error() != want {
			t.Fatalf("got  %v\nwant %s", err, want)
		}
	})
	// Only the scope gives this page a path, and it comes after the wrong configuration.
	config, cursor := pagination.DefaultConfig(), pagination.DefaultCursorConfig()
	config.MaximumSize, cursor.MaximumSize = -1, -1
	index := h.DefineRoute(h.RouteSpec{ID: "index", Method: h.GET, Access: h.Public}, h.StaticPath(""))
	item, scope := contract.StringJSON[refusalInput](), h.Within(h.DefineScope("/countries", "countries"))
	for name, err := range map[string]error{
		"numbered page": pagination.Validate(pagination.DefineNumbered(index, h.EmptyQuery(), item, config, scope)),
		"simple page":   pagination.Validate(pagination.DefineSimple(index, h.EmptyQuery(), item, config, scope)),
		"cursor page":   pagination.Validate(pagination.DefineCursor[authAccount](index, h.EmptyQuery(), item, cursor, scope)),
	} {
		t.Run(name, func(t *testing.T) {
			if want := "GET /countries (countries.index): " + config.Validate().Error(); err == nil || err.Error() != want {
				t.Fatalf("got  %v\nwant %s", err, want)
			}
		})
	}
}

// uncheckedTransport is a transport of an application that does not look at the binding.
type uncheckedTransport struct{ customHandlerTransport }

func (t uncheckedTransport) HandleBound(h.Binding[h.NoPath, h.NoQuery, h.NoBody, h.NoContent]) h.RouteRegistration {
	return t.Handle(func(context.Context, authInput) (h.NoContent, error) { return h.NoContent{}, nil })
}

// The adapters of an endpoint refuse a missing callback themselves, before or after the
// endpoint sees it.
func TestRefusedAdapterDeclarationNamesTheRoute(t *testing.T) {
	binding, redeemer := ticketEndpointSetup(t)
	signer, _ := compositionSigner(t)
	open, guarded := authEndpoint(h.Public), h.Authenticated(authEndpoint(h.Guarded), binding, binding.AnyActor())
	optional := h.OptionallyAuthenticated(open, binding)
	profile := func(access h.Access, options ...h.RouteOption) h.Route[h.NoPath] {
		return h.DefineRoute(h.RouteSpec{ID: "profile", Method: h.GET, Access: access}, h.StaticPath("/profile"), options...)
	}
	ticket := h.TicketAuthenticated(authEndpoint(h.Guarded), binding, redeemer, binding.AnyActor())
	redeemer.source = "another.source"
	text := contract.StringJSON[refusalInput]()
	page := func(access h.Access) pagination.NumberedEndpoint[h.NoPath, h.NoQuery, refusalInput] {
		return pagination.DefineNumbered(profile(access), h.EmptyQuery(), text, pagination.DefaultConfig())
	}
	resolver := modelbinding.Define(func(context.Context, h.NoPath) (value.Optional[authAccount], error) {
		return value.Optional[authAccount]{}, nil
	})
	type boundInput = modelbinding.Input[h.NoPath, h.NoQuery, h.NoBody, authAccount]
	bound := modelbinding.Bind(h.ForBinding(open), resolver)
	boundGuarded := modelbinding.BindAuthenticated(h.ForAuthenticatedBinding(guarded), resolver)
	order := h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "orders", Method: h.POST, Access: h.Public}, h.StaticPath("/orders")), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	guardedOrder := h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "orders", Method: h.POST, Access: h.Guarded}, h.StaticPath("/orders")), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	store, operation := openReplayTestStore(t), idempotency.Definition{ID: "orders", Version: 1}
	once := modelbinding.BindIdempotent(h.Idempotent(order, store, operation), resolver)
	guardedWrite := h.Authenticated(guardedOrder, binding, h.AllOf(h.Scopes(alternativeScopes(t, "orders.write"))))
	onceGuarded := modelbinding.BindAuthenticatedIdempotent(h.IdempotentAuthenticated(guardedWrite, store, operation), resolver)
	const read, write = "GET /profile (profile): ", "POST /orders (orders): "
	show := func(context.Context, boundInput) (h.NoContent, error) { return h.NoContent{}, nil }
	for _, test := range []struct {
		name  string
		route h.RouteRegistration
		want  string
	}{
		{"raw route", h.HandleRaw(profile(h.Public), nil), read + "invalid: route requires a handler"},
		{"raw route with a wrong option", h.HandleRaw(profile(h.Public, h.Timeout(-1)), nil), read + "invalid: route timeout must be positive and at most MaxRouteTimeout"},
		{"authenticated raw route", h.HandleAuthenticatedRaw(h.RouteAuthenticated(profile(h.Guarded), binding, binding.AnyActor()), nil), read + "invalid: authenticated raw route requires a handler"},
		{"optional raw route", h.HandleOptionalRaw(h.RouteOptionallyAuthenticated(profile(h.Public), binding), nil), read + "invalid: optional raw route requires a handler"},
		{"plain WebSocket", h.HandlePlainWebSocket(profile(h.Public),
			h.PlainAdmission[h.NoQuery, h.NoQuery]{}, plain.DefaultLimits(), text, text, "invalid", nil), read + "invalid: plain WebSocket requires a public static GET route and handler"},
		{"ticket without a redeemer", h.TicketAuthenticated(authEndpoint(h.Guarded), binding, nil, binding.AnyActor()).Handle(nil), read + "invalid: ticket authentication requires a redeemer"},
		{"ticket of another source", ticket.Handle(nil), read + "validate ticket redeemer: invalid: ticket redeemer does not match guard source"},
		{"signed endpoint without keys", h.Signed(open, h.URLSigner{}).Handle(nil), read + "invalid: signing keys have no active key"},
		{"signed raw route without keys", h.HandleSignedRaw(h.SignRoute(profile(h.Public), h.URLSigner{}), nil), read + "invalid: signing keys have no active key"},
		{"signed authenticated endpoint", h.SignedAuthenticated(guarded, signer).Handle(nil), read + "invalid: authenticated endpoint requires a handler"},
		{"signed authenticated endpoint without a binding", h.HandleSignedAuthenticatedBound(h.SignedAuthenticated(guarded, signer), nil), read + "invalid: authenticated endpoint requires a binding"},
		{"optional authentication", optional.Handle(nil), read + "invalid: optional authentication endpoint requires a handler"},
		{"optional authentication without a binding", h.HandleOptionalBound(optional, nil), read + "invalid: optional authentication endpoint requires a binding"},
		{"optional authentication without an authorization", h.AuthorizeOptionalActor(optional, nil).Handle(nil), read + "invalid: request authorization callback is missing"},
		{"authentication without a binding", h.HandleAuthenticatedBound(guarded, nil), read + "invalid: authenticated endpoint requires a binding"},
		{"authentication without an authorization", h.AuthorizeActor(guarded, nil).Handle(nil), read + "invalid: request authorization callback is missing"},
		{"idempotency without a store", h.PrepareIdempotent(h.Idempotent(open, nil, idempotency.Definition{}), nil), read + "invalid: idempotency store is undefined"},
		{"authenticated idempotency without a preparation", h.PrepareAuthenticatedIdempotent(h.IdempotentAuthenticated(guardedWrite, store, operation), nil), write + "invalid: authenticated idempotency preparation is missing"},
		{"authenticated idempotency with two mistakes", h.IdempotentAuthenticated(h.AuthorizeActor(guardedWrite, nil), store, operation).Handle(nil, nil), write + "invalid: authenticated idempotency requires scope and transaction callbacks"},
		{"endpoint without a binding", h.HandleBound(open, nil), read + "invalid: endpoint requires a binding"},
		{"binding", h.ForBinding(open).HandleBound(nil), read + "invalid: endpoint requires a binding"},
		{"authenticated binding", h.ForAuthenticatedBinding(guarded).HandleBound(nil), read + "invalid: endpoint requires a binding"},
		{"binding after validation", h.AfterValidation(customHandlerTransport{open}).HandleBound(nil), read + "invalid: endpoint requires a binding"},
		{"authenticated binding after validation", h.AfterAuthenticatedValidation(customAuthenticatedTransport{guarded}).HandleBound(nil), read + "invalid: endpoint requires a binding"},
		{"page", pagination.Handle(page(h.Public), nil), read + "invalid: endpoint requires a handler"},
		{"authenticated page", pagination.HandleAuthenticated(pagination.Authenticated(page(h.Guarded), binding, binding.AnyActor()), nil), read + "invalid: authenticated endpoint requires a handler"},
		{"model", bound.Handle(nil), read + "invalid: model binding requires a handler"},
		{"model on a transport of an application", modelbinding.Bind(uncheckedTransport{customHandlerTransport{open}}, resolver).Handle(nil), read + "invalid: model binding requires a handler"},
		{"model without a policy", modelbinding.AuthorizeResource(bound, nil).Handle(show), read + "invalid: resource authorization callback is missing"},
		{"model without a resolver", modelbinding.Bind(h.ForBinding(open), modelbinding.Resolver[h.NoPath, authAccount]{}).Handle(show), read + "invalid: model binding requires a resolver"},
		{"authenticated model", boundGuarded.Handle(nil), read + "invalid: authenticated model binding requires a handler"},
		{"authenticated model without a policy", modelbinding.AuthorizeAuthenticatedResource(boundGuarded, nil).Handle(nil), read + "invalid: resource authorization callback is missing"},
		{"idempotent model", once.Handle(nil, nil), write + "invalid: idempotent endpoint requires scope and transaction callbacks"},
		{"idempotent model without a policy", modelbinding.AuthorizeIdempotentResource(once, nil).Handle(nil, nil), write + "invalid: resource authorization callback is missing"},
		{"authenticated idempotent model", onceGuarded.Handle(nil, nil), write + "invalid: authenticated idempotency requires scope and transaction callbacks"},
		{"authenticated idempotent model without a policy", modelbinding.AuthorizeAuthenticatedIdempotentResource(onceGuarded, nil).Handle(nil, nil), write + "invalid: resource authorization callback is missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := h.NewRouter(test.route)
			if err == nil || err.Error() != test.want || !errors.Is(err, fault.Invalid) {
				t.Fatalf("got  %v\nwant %s", err, test.want)
			}
		})
	}
	if err := h.ValidateRoute(profile(h.Public, h.Timeout(-1))); err == nil || err.Error() != read+"invalid: route timeout must be positive and at most MaxRouteTimeout" {
		t.Fatal(err)
	}
}
