package http

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
)

func policyProbe(id string, scope Scope, options ...EndpointOption) RouteRegistration {
	route := DefineRoute(RouteSpec{ID: RouteID(id), Method: GET, Access: Public}, StaticPath("/"+id))
	return DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), append(options, Within(scope))...).Handle(
		func(context.Context, Input[NoPath, NoQuery, NoBody]) (NoContent, error) { return NoContent{}, nil })
}

func TestStrictPolicyRejectsInvalidMappingsAtRegistration(t *testing.T) {
	shape := DefineErrorShape(serviceDescriptor[ServiceFailure](t))
	type embeddedSource struct {
		FailureSource
		data []string
	}
	type embeddedTarget struct {
		FailureTarget
		data []string
	}
	var pointer *ErrorCode
	for _, test := range []struct {
		name       string
		row        FailureMapping
		diagnostic string
	}{
		{"embedded source", MapFailures(Conflict, embeddedSource{}), "mapping source"},
		{"embedded target", MapFailures(embeddedTarget{}, Conflict), "mapping target"},
		{"nil source", MapFailures(Conflict, pointer), "mapping source"},
		{"nil target", MapFailures(pointer, Conflict), "mapping target"},
		{"zero target", MapFailures(ErrorDeclaration{}, Conflict), "mapping target"},
		{"unknown source", MapFailures(Conflict, ErrorCode("unknown")), "mapping source"},
		{"unknown idempotency", MapFailures(IdempotencySource(idempotency.Code("unknown")), Conflict), "mapping target"},
		{"reserved plain target", MapFailures(DefineError(ErrorCode(idempotency.Capacity), 429, "Busy"), Conflict), "mapping target"},
		{"missing", MapFailures(Conflict, Conflict), "missing failure mapping"},
		{"duplicate", MapFailures(Conflict, Conflict, Conflict), "duplicate failure mapping"},
		{"zero row", FailureMapping{}, "mapping count"},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope := DefineScope("/api", "api").WithErrorPolicy(DefineErrorPolicy(shape, test.row))
			_, err := NewRouter(policyProbe("probe", scope))
			if err == nil || !strings.Contains(err.Error(), test.diagnostic) {
				t.Fatalf("registration = %v, want %q", err, test.diagnostic)
			}
		})
	}
}

func TestStrictPolicyValidatesConcreteOperations(t *testing.T) {
	temporary := DefineError("temporarily_unavailable", 429, "Try later")
	policy := serviceErrorPolicy(t, temporary)
	scope := DefineScope("/api", "api").WithErrorPolicy(policy)
	badDetails := DefineErrorDetails("busy", 409, "Busy", serviceDescriptor[ServiceResult](t))
	longDirect := DefineError("a_longer_direct_code_than_any_mapped_target_on_this_operation", 409, "Busy")
	limits := DefaultEndpointLimits()
	limits.Response.Bytes = len(`{"code":"temporarily_unavailable"}`)
	if _, err := NewRouter(policyProbe("wide", scope, Errors(longDirect)), policyProbe("short", scope, Limits(limits))); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name          string
		registrations []RouteRegistration
		want          string
	}{
		{"standalone no store", []RouteRegistration{policyProbe("probe", DefineScope("", "").WithNoStore())}, "operation probe: WithNoStore requires an error policy"},
		{"reserved direct", []RouteRegistration{policyProbe("probe", scope, Errors(DefineError(ErrorCode(idempotency.InProgress), 409, "Busy")))}, "cannot redeclare"},
		{"details", []RouteRegistration{policyProbe("probe", scope, Errors(badDetails))}, "without error details"},
		{"duplicate policy", []RouteRegistration{policyProbe("probe", scope.WithErrorPolicy(policy))}, "duplicate HTTP error policy"},
		{"long direct on tight sibling", []RouteRegistration{policyProbe("wide", scope, Errors(longDirect)), policyProbe("short", scope, Errors(longDirect), Limits(limits))}, "operation api.short"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewRouter(test.registrations...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("registration = %v, want %q", err, test.want)
			}
		})
	}
	for _, change := range []func(*contract.JSONLimits){func(l *contract.JSONLimits) { l.Depth = 0 }, func(l *contract.JSONLimits) { l.Steps = 1 }, func(l *contract.JSONLimits) { l.Nodes = 1 }, func(l *contract.JSONLimits) { l.Bytes = 1 }} {
		tight := DefaultEndpointLimits()
		change(&tight.Response)
		if _, err := NewRouter(policyProbe("small", scope, Limits(tight))); err == nil {
			t.Fatal("response budget accepted", tight.Response)
		}
	}
}

func TestStrictPolicyRejectsMismatchedShape(t *testing.T) {
	schema, err := serviceDescriptor[ServiceFailure](t).Description()
	if err != nil {
		t.Fatal(err)
	}
	for i := range schema.Types {
		if schema.Types[i].ID == schema.Root {
			schema.Types[i].Properties[0].Name = "reason"
		}
	}
	dto := contract.DefineJSON[ServiceFailure](schema)
	if err := dto.Validate(); err != nil {
		t.Fatal(err)
	}
	policy := DefineErrorPolicy(DefineErrorShape(dto))
	_, err = NewRouter(policyProbe("probe", DefineScope("", "").WithErrorPolicy(policy)))
	if err == nil || !strings.Contains(err.Error(), "HTTP error shape") {
		t.Fatal(err)
	}
}

func TestStrictShapeRequiresConcreteDTOIdentity(t *testing.T) {
	schema, err := serviceDescriptor[ServiceFailure](t).Description()
	if err != nil {
		t.Fatal(err)
	}
	type anonymous = struct {
		Code ErrorCode `json:"code"`
	}
	type OtherFailure struct {
		Code ErrorCode `json:"code"`
	}
	if shape := DefineErrorShape(contract.DefineJSONField[anonymous](schema)); shape.err == nil {
		t.Fatal("accepted an anonymous type")
	}
	if shape := DefineErrorShape(contract.DefineJSONField[OtherFailure](schema)); shape.err == nil {
		t.Fatal("accepted a different root identity")
	}
	if shape := DefineErrorShape(contract.StringJSON[string]()); shape.err == nil {
		t.Fatal("accepted a scalar")
	}
}

func TestPolicyRequiresConsistentTargetDefinitions(t *testing.T) {
	// The second target maps only idempotency failures, even on a non-idempotent route.
	target := DefineError("same_wire", 400, "Invalid.")
	for _, other := range []ErrorDeclaration{target, DefineError("same_wire", 503, "Invalid."), DefineError("same_wire", 400, "Different.")} {
		var rows []FailureMapping
		for _, d := range errorDefinitions {
			rows = append(rows, MapFailures(target, d.Code))
		}
		for _, d := range idempotencyDefinitions {
			rows = append(rows, MapFailures(other, IdempotencySource(idempotency.Code(d.Code))))
		}
		p := DefineErrorPolicy(DefineErrorShape(serviceDescriptor[ServiceFailure](t)), rows...)
		_, err := NewRouter(policyProbe("probe", DefineScope("", "").WithErrorPolicy(p)))
		if other == target {
			if p.err != nil || err != nil {
				t.Fatal("identical targets", err)
			}
		} else if p.err == nil || err == nil || !strings.Contains(err.Error(), "same_wire") {
			t.Fatal("conflicting target definitions accepted", err)
		}
	}
}

func TestStrictCatalogueBoundIndependentOfRegistrationOrder(t *testing.T) {
	direct := make([]ErrorDeclarationOption, contractmeta.MaxDeclarations)
	for i := range direct {
		direct[i] = DefineError(ErrorCode("direct_"+strconv.Itoa(i)), 409, "Conflict.")
	}
	ordinary := policyProbe("ordinary", DefineScope("", ""), Errors(direct...))
	strict := policyProbe("strict", admissionScope(t))
	if _, err := NewRouter(ordinary); err != nil {
		t.Fatal("ordinary catalogue", err)
	}
	for _, regs := range [][]RouteRegistration{{ordinary, strict}, {strict, ordinary}} {
		if _, err := NewRouter(regs...); err == nil || !strings.Contains(err.Error(), "catalogue is too large") {
			t.Fatal("mixed catalogue", err)
		}
	}
}

func TestPreparedErrorBodyRefusesConflictingTypeShapes(t *testing.T) {
	code := func() ErrorPolicy {
		type Collision struct {
			Code ErrorCode `json:"code"`
		}
		return identityPolicy[Collision](t)
	}
	reason := func() ErrorPolicy {
		type Collision struct {
			Code ErrorCode `json:"reason"`
		}
		return identityPolicy[Collision](t)
	}
	reg := func(name string, p ErrorPolicy) RouteRegistration {
		return policyProbe(name, DefineScope("", "").WithErrorPolicy(p))
	}
	first, second := reg("code", code()), reg("reason", reason())
	for _, pair := range [][]RouteRegistration{{first, second}, {second, first}} {
		if _, err := NewRouter(pair[0]); err != nil {
			t.Fatal("standalone shape", err)
		}
		if _, err := NewRouter(pair...); err == nil || !strings.Contains(err.Error(), "HTTP error shape has conflicting representations") {
			t.Fatalf("conflicting shapes: %v", err)
		}
	}
	if _, err := NewRouter(first, reg("same", code())); err != nil {
		t.Fatal("identical normalized shapes", err)
	}
}
