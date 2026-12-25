package http

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// TransactionHandler retains the concrete wire input/result and requires the
// runner-owned transaction. It cannot receive or write an HTTP response writer.
type TransactionHandler[P, Q, B, R any] func(context.Context, *database.Tx, Input[P, Q, B]) (R, error)

// TransactionPreparation runs on EVERY request, before claiming or replaying.
// Resolve current resource policy and trusted scope here. The returned closure
// may capture that request's concrete authorized models for the winning callback.
type TransactionPreparation[P, Q, B, R any] func(context.Context, Input[P, Q, B]) (idempotency.Scope, TransactionHandler[P, Q, B, R], error)

// IdempotentEndpoint binds a typed endpoint to a versioned store operation and
// replayable response headers.
type IdempotentEndpoint[P, Q, B, R any] struct {
	endpoint   Endpoint[P, Q, B, R]
	store      *idempotency.Store
	definition idempotency.Definition
	headers    func(context.Context, R) ([]ResponseHeader, error)
	wrap       func(RouteRegistration) RouteRegistration
	// signedURL is the signed link policy when wrap signs the registration.
	signedURL *SignedURLInfo
	err       error
}

// Idempotent supports transaction-bound JSON/empty operations on unsafe methods.
// Configure the ordinary endpoint's rules, hooks and response before adapting it.
func Idempotent[P, Q, B, R any](endpoint Endpoint[P, Q, B, R], store *idempotency.Store, definition idempotency.Definition) IdempotentEndpoint[P, Q, B, R] {
	return IdempotentEndpoint[P, Q, B, R]{endpoint: endpoint, store: store, definition: definition}
}

// IdempotentSigned binds signed endpoint execution to the versioned idempotency
// operation and preserves URL verification.
func IdempotentSigned[P, Q, B, R any](endpoint SignedEndpoint[P, Q, B, R], store *idempotency.Store, definition idempotency.Definition) IdempotentEndpoint[P, Q, B, R] {
	bound := Idempotent(endpoint.endpoint, store, definition)
	bound.err = ValidateSigned(endpoint)
	bound.signedURL = signedURLInfo(endpoint.signer.policy)
	bound.wrap = func(r RouteRegistration) RouteRegistration {
		return signedRegistration(r, endpoint.signer, endpoint.endpoint.route.spec, EndpointPattern(endpoint.endpoint), true)
	}
	return bound
}

// IdempotentEndpointID returns the underlying endpoint's route identifier.
func IdempotentEndpointID[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) RouteID {
	return EndpointID(e.endpoint)
}

// IdempotentHeaders prepares bounded application headers inside the transaction.
// Only Location, Content-Language and ETag are replayable. Cookies, credentials,
// security, framing and request/trace headers never enter the stored outcome.
func IdempotentHeaders[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R], prepare func(context.Context, R) ([]ResponseHeader, error)) IdempotentEndpoint[P, Q, B, R] {
	if prepare == nil || e.headers != nil {
		e.err = safeerror.NewFault(fault.Invalid, "idempotent response headers need one callback")
	}
	e.headers = prepare
	return e
}

// ValidateIdempotent checks the operation, store and endpoint, requiring replayable
// middleware and supported noncredential input and response contracts.
func ValidateIdempotent[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) error {
	return refusedRoute(e.endpoint.route.spec, e.endpoint.route.path.pattern, idempotentEndpointValidate(e))
}

func idempotentEndpointValidate[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) error {
	if e.endpoint.headers != nil {
		// Replays must reproduce the stored outcome exactly.
		return safeerror.NewFault(fault.Invalid, "idempotent endpoints declare replayable headers with IdempotentHeaders")
	}
	for _, err := range []error{e.err, ValidateEndpoint(e.endpoint), e.store.Validate(), e.definition.Validate()} {
		if err != nil {
			return err
		}
	}
	if e.endpoint.body.kind != payloadJSON && e.endpoint.body.kind != payloadEmpty && e.endpoint.body.kind != payloadForm {
		return safeerror.NewFault(fault.Invalid, "idempotent endpoints require JSON, form or empty input")
	}
	if e.endpoint.response.credentials || e.endpoint.response.kind != payloadJSON && e.endpoint.response.kind != payloadEmpty {
		return safeerror.NewFault(fault.Invalid, "idempotent endpoints require a non-credential JSON or empty response")
	}
	if len(e.endpoint.response.statuses) > 1 {
		return safeerror.NewFault(fault.Invalid, "idempotent endpoints require a single success status")
	}
	switch EndpointMethod(e.endpoint) {
	case POST, PUT, PATCH, DELETE:
	default:
		return safeerror.NewFault(fault.Invalid, "idempotency requires an unsafe operation method")
	}
	if err := validateIdempotentMiddlewares(e.endpoint.route.middlewares); err != nil {
		return err
	}
	if e.endpoint.response.kind == payloadJSON && e.endpoint.response.decodeJSON == nil {
		return safeerror.NewFault(fault.Invalid, "idempotent response codec cannot restore its concrete result")
	}

	return nil
}
func idempotentEndpointDescribed[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) Endpoint[P, Q, B, R] {
	endpoint := e.endpoint
	info := idempotencyInfo(e.definition, e.store.Config(), e.headers != nil)
	if len(endpoint.query.headerFields) != 0 {
		info.Fingerprint = idempotencyFingerprintV2
	}
	endpoint.idempotency = &info
	endpoint.limits.Body.Bytes = min(endpoint.limits.Body.Bytes, e.store.Config().MaxInputBytes)
	if endpoint.body.kind == payloadForm {
		endpoint.limits.Form.Bytes = min(endpoint.limits.Form.Bytes, e.store.Config().MaxInputBytes)
	}
	if endpoint.route.policy != nil {
		// Canonical outcomes are separate from the business error allowlist.
		return endpoint
	}
	return ConfigureEndpoint(endpoint, Errors(idempotencyErrors()...))
}

// InspectIdempotent validates the endpoint and returns its idempotency and optional
// signed-URL metadata.
func InspectIdempotent[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) (EndpointInfo, error) {
	if err := ValidateIdempotent(e); err != nil {
		return EndpointInfo{}, err
	}
	info, err := InspectEndpoint(idempotentEndpointDescribed(e))
	if e.signedURL != nil {
		info.Route.SignedURL = e.signedURL
	}
	return info, err
}
func idempotentEndpointContributionContract[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R]) contributionContract {
	result := endpointContributionContract(e.endpoint)
	result.idempotency = e.definition
	result.signed = e.wrap != nil
	return result
}

// Handle derives trusted scope after the endpoint's validation and authorization.
// Scope callbacks must authenticate/verify public webhook requests on every call.
func (e IdempotentEndpoint[P, Q, B, R]) Handle(scope func(context.Context, Input[P, Q, B]) (idempotency.Scope, error), handler TransactionHandler[P, Q, B, R]) RouteRegistration {
	if scope == nil || handler == nil {
		return InvalidRouteRegistration(refusedRoute(e.endpoint.route.spec, e.endpoint.route.path.pattern, safeerror.NewFault(fault.Invalid, "idempotent endpoint requires scope and transaction callbacks")))
	}
	return PrepareIdempotent(e, func(ctx context.Context, in Input[P, Q, B]) (idempotency.Scope, TransactionHandler[P, Q, B, R], error) {
		identity, err := scope(ctx, in)
		return identity, handler, err
	})
}

// PrepareIdempotent is the typed composition boundary for authenticated/model-bound
// adapters. Policy and binding run before Run on both new requests and replays.
func PrepareIdempotent[P, Q, B, R any](e IdempotentEndpoint[P, Q, B, R], prepare TransactionPreparation[P, Q, B, R]) RouteRegistration {
	if err := ValidateIdempotent(e); err != nil {
		return InvalidRouteRegistration(err)
	}
	if prepare == nil {
		return InvalidRouteRegistration(refusedRoute(e.endpoint.route.spec, e.endpoint.route.path.pattern, safeerror.NewFault(fault.Invalid, "idempotent endpoint requires request preparation")))
	}
	operation, err := idempotency.Define(e.store, e.definition, idempotentEndpointInputEncoding(e), idempotentEndpointOutputEncoding(e))
	if err != nil {
		return InvalidRouteRegistration(refusedRoute(e.endpoint.route.spec, e.endpoint.route.path.pattern, err))
	}
	endpoint := idempotentEndpointDescribed(e)
	registration := endpointHandlePrepared(endpoint, func(ctx context.Context, in Input[P, Q, B], strict *strictResponse) (preparedResponse, error) {
		identity, handler, err := prepare(ctx, in)
		if err != nil {
			return preparedResponse{}, err
		}
		if handler == nil {
			return preparedResponse{}, InternalError.WithCause(nil)
		}
		key, ok := ctx.Value(idempotencyKeyContext{}).(idempotency.Key)
		if !ok {
			if endpoint.route.policy != nil {
				return preparedResponse{}, certifiedFailure(strict, idempotency.BadKey, nil, 0)
			}
			return preparedResponse{}, IdempotencyBadKey
		}
		result, err := operation.Run(ctx, identity, key, in, idempotency.Handler[Input[P, Q, B], R](handler))
		if !result.Committed() {
			if endpoint.route.policy != nil {
				if source, ok := result.FailureSource(); ok {
					return preparedResponse{}, certifiedFailure(strict, source, err, e.store.Config().DuplicateWait)
				}
				if err == nil {
					return preparedResponse{}, InternalError.WithCause(nil)
				}
				return preparedResponse{}, translateError(endpoint.translations, err)
			}
			return preparedResponse{}, translateError(endpoint.translations, idempotencyHTTPError(err, e.store.Config().DuplicateWait))
		}
		stored, decodeErr := decodeStoredResponse(result.Encoded(), e.endpoint.response.status, e.headers != nil)
		if decodeErr != nil {
			if endpoint.route.policy != nil {
				return preparedResponse{}, certifiedFailure(strict, idempotency.Unavailable, decodeErr, e.store.Config().DuplicateWait)
			}
			return preparedResponse{}, IdempotencyUnavailable.WithCause(decodeErr)
		}
		return preparedResponse{data: stored.Body, headers: stored.Headers, operational: err}, nil
	})
	registration.contract = idempotentEndpointContributionContract(e)
	if e.wrap != nil {
		registration = e.wrap(registration)
		registration.handler = idempotentHTTPHandler{registration.handler}
	}
	return registration
}

var idempotencyDefinitions = [...]ErrorDefinition{
	{Code: ErrorCode(idempotency.BadKey), Status: 400, Message: "A valid idempotency key is required."},
	{Code: ErrorCode(idempotency.Mismatch), Status: 409, Message: "This key belongs to a different submission."},
	{Code: ErrorCode(idempotency.InProgress), Status: 409, Message: "This submission is still in progress. Retry with the same key."},
	{Code: ErrorCode(idempotency.Capacity), Status: 429, Message: "Idempotency admission capacity is unavailable."},
	{Code: ErrorCode(idempotency.Unavailable), Status: 503, Message: "The operation outcome is unavailable. Retry with the same key."},
}

var (
	// IdempotencyBadKey is the 400 response for a request that lacks exactly one well-formed Idempotency-Key header
	// within the store's length limit.
	IdempotencyBadKey = ErrorDeclaration{definition: idempotencyDefinitions[0]}
	// IdempotencyMismatch is the 409 response for a key that already stored the outcome of a different input or declared
	// request contract. The client sends a different input under another key. An unchanged retry that gets this answer
	// follows a committed submission: the client reads the affected resource instead of using a new key.
	IdempotencyMismatch = ErrorDeclaration{definition: idempotencyDefinitions[1]}
	// IdempotencyInProgress is the 409 response when the submission holding this key has not committed within
	// DuplicateWait. The client retries with the same key.
	IdempotencyInProgress = ErrorDeclaration{definition: idempotencyDefinitions[2]}
	// IdempotencyCapacity is the 429 response when the caller's unexpired outcomes reach MaxRetainedPerCaller. The
	// operation does not run; quota frees only as stored outcomes expire.
	IdempotencyCapacity = ErrorDeclaration{definition: idempotencyDefinitions[3]}
	// IdempotencyUnavailable is the 503 response when no operation slot is free, a commit or stored outcome cannot be
	// resolved or replayed, or a lock wait inside the operation other than the duplicate claim times out (in the
	// handler, only without a strict error policy). The client retries with the same key and input. Other database
	// failures are not this.
	IdempotencyUnavailable = ErrorDeclaration{definition: idempotencyDefinitions[4]}
)

func idempotencyErrors() []ErrorDeclarationOption {
	return []ErrorDeclarationOption{IdempotencyBadKey, IdempotencyMismatch, IdempotencyInProgress, IdempotencyCapacity, IdempotencyUnavailable}
}

type idempotencyRetryError struct {
	ErrorDeclaration
	cause error
	retry time.Duration
}

// Unwrap returns the underlying idempotency failure.
func (e *idempotencyRetryError) Unwrap() error { return e.cause }

// Only the parser, execution result and committed-response decoder can install
// the failure for this request. Returning a declaration with equal metadata, or
// wrapping this error in a business failure, does not acquire its provenance.
func certifiedFailure(strict *strictResponse, code idempotency.Code, cause error, wait time.Duration) error {
	d, ok := IdempotencySource(code).definition()
	if !ok {
		return InternalError.WithCause(cause)
	}
	switch code {
	case idempotency.InProgress, idempotency.Capacity, idempotency.Unavailable:
	default:
		wait = 0
	}
	outcome := &idempotencyRetryError{ErrorDeclaration{definition: d}, cause, wait}
	strict.outcome = outcome
	return outcome
}

func idempotencyHTTPError(err error, wait time.Duration) error {
	switch {
	case err == nil:
		return InternalError.WithCause(nil)
	case errorgraph.Is(err, idempotency.BadKey):
		return IdempotencyBadKey.WithCause(err)
	case errorgraph.Is(err, idempotency.Mismatch):
		return IdempotencyMismatch.WithCause(err)
	case errorgraph.Is(err, idempotency.InProgress):
		return &idempotencyRetryError{IdempotencyInProgress, err, wait}
	case errorgraph.Is(err, idempotency.Capacity):
		return &idempotencyRetryError{IdempotencyCapacity, err, wait}
	case errorgraph.Is(err, idempotency.Unavailable):
		return &idempotencyRetryError{IdempotencyUnavailable, err, wait}
	default:
		return err
	}
}
