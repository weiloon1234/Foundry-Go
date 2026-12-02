package clientcontracts

import (
	"context"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	h "github.com/weiloon1234/Foundry-Go/http"
	idem "github.com/weiloon1234/Foundry-Go/idempotency"
)

// ErrorShapeClientFixture supplies the native client gate with the same assembled
// routes that produced its manifest. Two routes deliberately share a DTO.
func ErrorShapeClientFixture(t *testing.T) (*h.Router, *manifest.Manifest) {
	t.Helper()
	temporary := h.DefineError("temporarily_unavailable", 503, "Temporarily unavailable.")
	service := func(name h.RouteID, badRequest h.FailureTarget) h.Scope {
		var rows []h.FailureMapping
		for _, def := range h.ErrorDefinitions() {
			var target h.FailureTarget = def.Code
			switch def.Code {
			case h.BadRequest:
				target = badRequest
			case h.RateLimited, h.InternalError, h.Unavailable:
				target = temporary
			}
			rows = append(rows, h.MapFailures(target, def.Code))
		}
		for _, code := range []idem.Code{idem.BadKey, idem.Mismatch, idem.InProgress, idem.Capacity, idem.Unavailable} {
			source := h.IdempotencySource(code)
			rows = append(rows, h.MapFailures(source, source))
		}
		return h.DefineScope("/"+string(name), name).WithNoStore().WithErrorPolicy(h.DefineErrorPolicy(ServiceFailureErrorShape(), rows...))
	}
	limits := h.DefaultEndpointLimits()
	limits.Response.Bytes, limits.Response.Depth, limits.Response.Nodes, limits.Response.Steps = 96, 1, 8, 8
	probe := func(scope h.Scope, name h.RouteID, method h.Method, failure h.ErrorCode) h.RouteRegistration {
		route := h.DefineRoute(h.RouteSpec{ID: name, Method: method, Access: h.Public}, h.StaticPath("/"+string(name)))
		return h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204), h.Within(scope), h.Limits(limits)).
			Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
				return h.NoContent{}, failure
			})
	}
	primary := service("service", invalidInput)
	router, err := h.NewRouter(
		probe(primary, "probe", h.POST, h.BadRequest), probe(primary, "head", h.HEAD, h.Unavailable),
		probe(service("alternate", h.BadRequest), "probe", h.POST, h.BadRequest),
		queueRegistration(h.DefineScope("", "")), MemberCreate.Handle(HandleMemberCreate),
	)
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	return router, source
}

func TestStrictErrorProjectionRoots(t *testing.T) {
	_, source := ErrorShapeClientFixture(t)
	projected, err := source.Project(manifest.Selection{Routes: []h.RouteID{"queues"}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := projected.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.HTTP) != 1 {
		t.Fatal("queue projection operations", len(doc.HTTP))
	}
	op := doc.HTTP[0]
	p := op.ErrorPresentation
	if p == nil || len(p.Map) != len(h.ErrorDefinitions()) || p.Map[h.BadRequest] != "invalid_request" ||
		p.NoStore || slices.Contains(op.Errors, "invalid_request") || !slices.Contains(op.Errors, "queue_busy") {
		t.Fatal("queue sources, direct errors or mapped codes changed")
	}
	types := map[string]bool{}
	for _, typ := range doc.Types {
		types[string(typ.ID)] = true
	}
	prefix := "foundry.test/consumer/clientcontracts."
	if string(p.Shape) != prefix+"QueueFailure" || !types[string(p.Shape)] || types[prefix+"ServiceFailure"] {
		t.Fatal("queue projection retained incorrect shape roots")
	}
	codes := map[h.ErrorCode]bool{}
	for _, def := range doc.Errors {
		codes[def.Code] = true
	}
	if !codes["invalid_request"] || !codes["queue_busy"] || codes["temporarily_unavailable"] || codes["member_exists"] {
		t.Fatal("queue projection retained incorrect error definitions")
	}
}
