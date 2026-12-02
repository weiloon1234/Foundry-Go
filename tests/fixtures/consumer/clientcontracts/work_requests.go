package clientcontracts

import (
	"context"
	"errors"
	stdhttp "net/http"
	"net/netip"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/contract"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	idem "github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

// doc-example:begin strict-service-policy
var notAuthorized = foundryhttp.DefineError("not_authorized", 403, "Not authorized.")
var approvalDenied = foundryhttp.DefineError("approval_denied", 403, "An external reviewer owns this approval.")
var alreadyApproved = foundryhttp.DefineError("already_approved", 409, "Reservation already approved.")
var purposeMismatch = foundryhttp.DefineError("purpose_mismatch", 409, "The work belongs to a different purpose.")
var unknownReservation = foundryhttp.DefineError("reservation_unknown", 409, "Unknown reservation.")
var reservationConflict = foundryhttp.DefineError("reservation_conflict", 409, "Reservation conflict.")
var approvalRequired = foundryhttp.DefineError("approval_required", 409, "Approval required.")
var temporarilyUnavailable = foundryhttp.DefineError("temporarily_unavailable", 429, "Temporarily unavailable.")
var requestTooLarge = foundryhttp.DefineError("too_large", 413, "Request too large.")
var unsupportedContent = foundryhttp.DefineError("content_type", 415, "Unsupported content type.")

func workServiceScope(parent foundryhttp.Scope) foundryhttp.Scope {
	id := foundryhttp.IdempotencySource
	return foundryhttp.DefineScope("/service", "service").Within(parent).WithNoStore().WithErrorPolicy(
		foundryhttp.DefineErrorPolicy(ServiceFailureErrorShape(),
			foundryhttp.MapFailures(invalidInput, foundryhttp.BadRequest, foundryhttp.ValidationFailed, id(idem.BadKey)),
			foundryhttp.MapFailures(requestTooLarge, foundryhttp.PayloadTooLarge),
			foundryhttp.MapFailures(unsupportedContent, foundryhttp.UnsupportedMediaType),
			foundryhttp.MapFailures(temporarilyUnavailable, foundryhttp.RateLimited, foundryhttp.InternalError, foundryhttp.Unavailable,
				id(idem.Capacity), id(idem.Unavailable)),
			foundryhttp.MapFailures(notAuthorized, foundryhttp.Unauthenticated, foundryhttp.Forbidden, foundryhttp.MFARequired),
			foundryhttp.MapFailures(invalidInput, foundryhttp.NotFound, foundryhttp.MethodNotAllowed, foundryhttp.NotAcceptable,
				foundryhttp.RequestTimeout, foundryhttp.PreconditionFailed, foundryhttp.RangeNotSatisfiable),
			foundryhttp.MapFailures(reservationConflict, foundryhttp.Conflict, id(idem.Mismatch), id(idem.InProgress)),
		))
}

// doc-example:end strict-service-policy

var invitationRequired = foundryhttp.DefineError("invitation_required", 401, "An invitation is required.")
var invitationInvalid = foundryhttp.DefineError("invitation_invalid", 401, "Invalid invitation.")
var purposeUnavailable = foundryhttp.DefineError("purpose_unavailable", 403, "Applications for this purpose are closed.")
var applicationExists = foundryhttp.DefineError("application_exists", 409, "An application already exists.")
var nameTooLong = foundryhttp.DefineError("name_too_long", 422, "Work name is too long.")
var nameInvalid = foundryhttp.DefineError("name_invalid", 422, "Work names must be single path segments.")

type workHeaders struct {
	Purpose    string
	Invitation value.Optional[string]
}

var workPurpose = foundryhttp.HeaderParam("X-Work-Purpose", foundryhttp.StringQuery[string](), func(p *workHeaders) *string { return &p.Purpose })
var workParameters = foundryhttp.DefineQuery(workPurpose)
var applicationParameters = foundryhttp.DefineQuery(workPurpose, foundryhttp.OptionalHeaderParam("X-Work-Invitation", foundryhttp.StringQuery[string](),
	func(p *workHeaders) *value.Optional[string] { return &p.Invitation }))

type workInput = foundryhttp.Input[foundryhttp.NoPath, workHeaders, string]

// doc-example:begin work-request-quota
type workReservations struct {
	mu sync.Mutex

	// A reservation is either awaiting approval (false) or approved (true).
	byPurpose map[string]map[string]bool
}

func (r *workReservations) reserve(_ context.Context, in workInput) (QueueStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	open, ok := r.byPurpose[in.Query.Purpose]
	if !ok {
		return QueueStatus{}, notAuthorized
	}
	if _, exists := open[in.Body]; exists {
		return QueueStatus{}, reservationConflict
	}
	for purpose, reservations := range r.byPurpose {
		if purpose != in.Query.Purpose {
			if _, exists := reservations[in.Body]; exists {
				return QueueStatus{}, purposeMismatch
			}
		}
	}
	if len(open) >= 8 {
		return QueueStatus{}, temporarilyUnavailable
	}
	open[in.Body] = false
	return QueueStatus{Ready: true}, nil
}

// doc-example:end work-request-quota

func (r *workReservations) approve(_ context.Context, in workInput) (QueueStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	open := r.byPurpose[in.Query.Purpose]
	approved, exists := open[in.Body]
	if !exists {
		return QueueStatus{}, unknownReservation
	}
	if in.Query.Purpose == "external-review" {
		return QueueStatus{}, approvalDenied
	}
	if approved {
		return QueueStatus{}, alreadyApproved
	}
	open[in.Body] = true
	return QueueStatus{Ready: true}, nil
}

func (r *workReservations) release(_ context.Context, in workInput) (QueueStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	open := r.byPurpose[in.Query.Purpose]
	approved, ok := open[in.Body]
	if !ok {
		return QueueStatus{}, unknownReservation
	}
	if !approved {
		return QueueStatus{}, approvalRequired
	}
	delete(open, in.Body)
	return QueueStatus{Ready: true}, nil
}

func (r *workReservations) status(_ context.Context, in workInput) (QueueStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	approved, exists := r.byPurpose[in.Query.Purpose][in.Body]
	if !exists {
		return QueueStatus{}, unknownReservation
	}
	return QueueStatus{Ready: approved}, nil
}

type workHandler = foundryhttp.Handler[foundryhttp.NoPath, workHeaders, string, QueueStatus]

// WorkInvitation verifies an invitation to apply for one purpose. The application owns
// verification and supplies the purpose bound to a valid invitation.
type WorkInvitation func(context.Context, secret.String) (value.Optional[string], error)

func (verify WorkInvitation) application(handle workHandler) workHandler {
	return func(ctx context.Context, in workInput) (QueueStatus, error) {
		invitation, ok := in.Query.Invitation.Get()
		if !ok || invitation == "" {
			return QueueStatus{}, invitationRequired
		}
		grant, err := verify(ctx, secret.New(invitation))
		if err != nil {
			return QueueStatus{}, err
		}
		purpose, ok := grant.Get()
		if !ok {
			return QueueStatus{}, invitationInvalid
		}
		if purpose != in.Query.Purpose || purpose == "external-review" {
			return QueueStatus{}, purposeUnavailable
		}
		if len(in.Body) > 128 {
			return QueueStatus{}, nameTooLong
		}
		if in.Body == "." || in.Body == ".." || strings.ContainsAny(in.Body, "/\\") {
			return QueueStatus{}, nameInvalid
		}
		result, err := handle(ctx, in)
		switch err {
		case temporarilyUnavailable:
			return QueueStatus{}, foundryhttp.RateLimited
		case notAuthorized, approvalDenied:
			return QueueStatus{}, purposeUnavailable
		case reservationConflict, purposeMismatch, alreadyApproved:
			return QueueStatus{}, applicationExists
		}
		return result, err
	}
}

var workApplicationNoStore = foundryhttp.DefineMiddleware("work.no-store", func(next stdhttp.Handler) (stdhttp.Handler, error) {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	}), nil
})

// doc-example:begin work-request-options
type workRoute struct {
	name    foundryhttp.RouteID
	query   foundryhttp.Query[workHeaders]
	path    string
	bodyMax int64
	ip      ratelimit.Declaration[netip.Addr]
}

func defineWorkRoute(name foundryhttp.RouteID, query foundryhttp.Query[workHeaders], path string, bodyMax int64) workRoute {
	return workRoute{name, query, path, bodyMax, ratelimit.Define(ratelimit.Name("work-"+string(name)), keyspace.TextKeys[netip.Addr](), ratelimit.PerMinute(32))}
}

func (r workRoute) register(scope foundryhttp.Scope, store *ratelimit.Store, limits foundryhttp.EndpointLimits,
	handle workHandler, direct ...foundryhttp.ErrorDeclarationOption) foundryhttp.RouteRegistration {
	limiter, err := r.ip.Bind(store)
	if err != nil {
		return foundryhttp.InvalidRouteRegistration(err)
	}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: r.name, Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath(r.path))
	endpoint := foundryhttp.DefineEndpoint(route, r.query, foundryhttp.JSONBody(contract.StringJSON[string]()), QueueStatusResponse(200),
		foundryhttp.Within(scope), foundryhttp.Use(foundryhttp.RateLimitByIP(limiter)), foundryhttp.BodyLimit(r.bodyMax), foundryhttp.Limits(limits), foundryhttp.Errors(direct...))
	return foundryhttp.ValidateBody(endpoint, validation.NonBlank[string]()).Handle(handle)
}

// doc-example:end work-request-options

var reserveWork = defineWorkRoute("reserve", workParameters, "/reservations", 4<<10)
var approveWork = defineWorkRoute("approve", workParameters, "/approvals", 4<<10)
var inspectWork = defineWorkRoute("inspect", workParameters, "/reports", 64<<10)
var releaseWork = defineWorkRoute("release", workParameters, "/releases", 64<<10)
var startWork = defineWorkRoute("start", applicationParameters, "/start", 4<<10)
var submitWork = defineWorkRoute("submit", applicationParameters, "", 64<<10)
var statusWork = defineWorkRoute("status", applicationParameters, "/status", 4<<10)

// doc-example:begin configured-work-requests
// WorkApplication assembles public work reservations and their client contracts.
func WorkApplication(ctx context.Context, settings application.Settings, proxy foundryhttp.TrustedProxyConfig, store *ratelimit.Store, verify WorkInvitation) (*application.App, error) {
	if verify == nil {
		return nil, errors.New("work application requires an invitation verifier")
	}
	parent := foundryhttp.DefineScope("/api/work/v1", "work")
	service := workServiceScope(parent)
	applications := foundryhttp.DefineScope("/applications", "applications").Within(parent).WithMiddleware(workApplicationNoStore)
	reservations := &workReservations{byPurpose: map[string]map[string]bool{"build": {}, "review": {}, "external-review": {}}}
	ordinary := foundryhttp.DefaultEndpointLimits()
	strict := ordinary
	strict.Response.Bytes = min(strict.Response.Bytes, 16_384)
	strict.Response.Depth = min(strict.Response.Depth, 31)
	return application.New(settings).Use(foundryhttp.TrustedProxy(proxy)).HTTP(func(application.Services) ([]foundryhttp.RouteRegistration, error) {
		return []foundryhttp.RouteRegistration{
			reserveWork.register(service, store, strict, reservations.reserve, notAuthorized, reservationConflict, purposeMismatch, temporarilyUnavailable),
			approveWork.register(service, store, strict, reservations.approve, unknownReservation, approvalDenied, alreadyApproved),
			inspectWork.register(service, store, strict, reservations.status, unknownReservation),
			releaseWork.register(service, store, strict, reservations.release, unknownReservation, approvalRequired),
			startWork.register(applications, store, ordinary, verify.application(reservations.reserve), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, applicationExists),
			submitWork.register(applications, store, ordinary, verify.application(reservations.approve), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, applicationExists, unknownReservation),
			statusWork.register(applications, store, ordinary, verify.application(reservations.status), invitationRequired, invitationInvalid, purposeUnavailable, nameTooLong, nameInvalid, unknownReservation),
			queueRegistration(parent),
		}, nil
	}).Build(ctx)
}

// doc-example:end configured-work-requests
