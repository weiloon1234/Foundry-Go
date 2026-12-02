package clientcontracts

import (
	"context"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
)

// doc-example:begin strict-error-dtos

//foundry:dto http=error
type ServiceFailure struct {
	Code foundryhttp.ErrorCode `json:"code"`
}

//foundry:dto http=error
type QueueFailure struct {
	Reason foundryhttp.ErrorCode `json:"reason"`
}

// doc-example:end strict-error-dtos

//foundry:dto http=response
type QueueStatus struct {
	Ready bool `json:"ready"`
}

// doc-example:begin strict-queue-policy
var queueBusy = foundryhttp.DefineError("queue_busy", 409, "Queue is busy.")
var invalidInput = foundryhttp.DefineError("invalid_request", 400, "Invalid request.")

func queueScope(parent foundryhttp.Scope) foundryhttp.Scope {
	id := foundryhttp.IdempotencySource
	return foundryhttp.DefineScope("/queues", "queues").Within(parent).WithErrorPolicy(
		foundryhttp.DefineErrorPolicy(QueueFailureErrorShape(),
			foundryhttp.MapFailures(invalidInput, foundryhttp.BadRequest, foundryhttp.Conflict,
				foundryhttp.Forbidden, foundryhttp.MethodNotAllowed, foundryhttp.MFARequired,
				foundryhttp.NotAcceptable, foundryhttp.NotFound, foundryhttp.PayloadTooLarge,
				foundryhttp.PreconditionFailed, foundryhttp.RangeNotSatisfiable, foundryhttp.RequestTimeout,
				foundryhttp.Unauthenticated, foundryhttp.UnsupportedMediaType, foundryhttp.ValidationFailed,
				id(idempotency.BadKey), id(idempotency.Mismatch)),
			foundryhttp.MapFailures(foundryhttp.RateLimited, foundryhttp.RateLimited, id(idempotency.Capacity)),
			foundryhttp.MapFailures(foundryhttp.Unavailable, foundryhttp.InternalError, foundryhttp.Unavailable, id(idempotency.Unavailable)),
			foundryhttp.MapFailures(id(idempotency.InProgress), id(idempotency.InProgress)),
		))
}

func queueRegistration(parent foundryhttp.Scope) foundryhttp.RouteRegistration {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "probe", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/probe"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), QueueStatusResponse(200),
		foundryhttp.Within(queueScope(parent)), foundryhttp.Errors(queueBusy))
	return endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (QueueStatus, error) {
		return QueueStatus{}, queueBusy
	})
}

// doc-example:end strict-queue-policy
