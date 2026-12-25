package http

import (
	"context"
	"encoding/json"
	stdhttp "net/http"
	"slices"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// ErrorCode is a transport classification with a fixed public message and HTTP
// status. Built-in codes implement error, so a handler may return NotFound or
// wrap it with an ordinary Go error. Custom codes require DefineError; returning
// an undeclared code alone exposes InternalError.
type ErrorCode string

const (
	// BadRequest is the 400 response "Invalid request".
	BadRequest ErrorCode = "bad_request"
	// Unauthenticated is the 401 response "Authentication required": no valid credential, a failed sign-in or an
	// invalid webhook signature.
	Unauthenticated ErrorCode = "unauthenticated"
	// Forbidden is the 403 response "Access denied".
	Forbidden ErrorCode = "forbidden"
	// MFARequired is the 403 response "Additional authentication required", sent for a credential that still
	// needs its second factor.
	MFARequired ErrorCode = "mfa_required"
	// NotFound is the 404 response "Resource not found".
	NotFound ErrorCode = "not_found"
	// NotAcceptable is the 406 response "No acceptable response encoding": Compression cannot satisfy the
	// request's Accept-Encoding.
	NotAcceptable ErrorCode = "not_acceptable"
	// MethodNotAllowed is the 405 response "Method not allowed", used when the path exists for other methods;
	// the router lists them in Allow.
	MethodNotAllowed ErrorCode = "method_not_allowed"
	// Conflict is the 409 response "Request conflicts with current state".
	Conflict ErrorCode = "conflict"
	// PreconditionFailed is the 412 response used when a conditional request's precondition fails.
	PreconditionFailed ErrorCode = "precondition_failed"
	// RangeNotSatisfiable is the 416 response for a file Range header that is malformed or outside the file.
	RangeNotSatisfiable ErrorCode = "range_not_satisfiable"
	// ValidationFailed is the 422 response "Validation failed".
	ValidationFailed ErrorCode = "validation_failed"
	// PayloadTooLarge is the 413 response "Payload too large": a request body or upload exceeds its limit.
	PayloadTooLarge ErrorCode = "payload_too_large"
	// UnsupportedMediaType is the 415 response for a request body whose Content-Type the endpoint does not accept.
	UnsupportedMediaType ErrorCode = "unsupported_media_type"
	// RequestTimeout is the 408 response "Request timed out": the request's deadline ended while its input was
	// still being read.
	RequestTimeout ErrorCode = "request_timeout"
	// RateLimited is the 429 response "Rate limit exceeded", from a rate limit or a sign-in lockout; Retry-After
	// is set when the delay is known.
	RateLimited ErrorCode = "rate_limited"
	// InternalError is the 500 response "Internal server error", used for any failure without another
	// classification, including an undeclared application code; the cause is never sent.
	InternalError ErrorCode = "internal_error"
	// Unavailable is the 503 response "Service unavailable"; the framework uses it while draining or in maintenance and when a dependency such as a file source, authentication backend or rate-limit store fails.
	// A handler's database.Unavailable answers it when the failed operation wrote nothing: it reports database.NoCommit, as every operation without a connection does, or database.RolledBack, or the request is GET or HEAD. Otherwise it stays InternalError.
	Unavailable ErrorCode = "unavailable"
)

// ErrorDefinition is the shared runtime/client-contract description of a code.
// Returned definitions are value snapshots; editing one cannot change behavior.
type ErrorDefinition struct {
	// Code is the stable identifier a response carries as error_code.
	Code ErrorCode `json:"error_code"`
	// Status is the HTTP status sent with Code.
	Status int `json:"status"`
	// Message is the declared public text; an application with locales may send a translation instead.
	Message string `json:"message"`
	// DetailsType is empty for errors without details.
	// Example: definition.DetailsType == schema.Root.
	DetailsType contract.TypeID `json:"details_type,omitempty"`
}

var errorDefinitions = [...]ErrorDefinition{
	{Code: BadRequest, Status: stdhttp.StatusBadRequest, Message: "Invalid request"},
	{Code: Unauthenticated, Status: stdhttp.StatusUnauthorized, Message: "Authentication required"},
	{Code: Forbidden, Status: stdhttp.StatusForbidden, Message: "Access denied"},
	{Code: MFARequired, Status: stdhttp.StatusForbidden, Message: "Additional authentication required"},
	{Code: NotFound, Status: stdhttp.StatusNotFound, Message: "Resource not found"},
	{Code: NotAcceptable, Status: stdhttp.StatusNotAcceptable, Message: "No acceptable response encoding"},
	{Code: MethodNotAllowed, Status: stdhttp.StatusMethodNotAllowed, Message: "Method not allowed"},
	{Code: Conflict, Status: stdhttp.StatusConflict, Message: "Request conflicts with current state"},
	{Code: PreconditionFailed, Status: stdhttp.StatusPreconditionFailed, Message: "Request precondition failed"},
	{Code: RangeNotSatisfiable, Status: stdhttp.StatusRequestedRangeNotSatisfiable, Message: "Requested range is not satisfiable"},
	{Code: ValidationFailed, Status: stdhttp.StatusUnprocessableEntity, Message: "Validation failed"},
	{Code: PayloadTooLarge, Status: stdhttp.StatusRequestEntityTooLarge, Message: "Payload too large"},
	{Code: UnsupportedMediaType, Status: stdhttp.StatusUnsupportedMediaType, Message: "Unsupported media type"},
	{Code: RequestTimeout, Status: stdhttp.StatusRequestTimeout, Message: "Request timed out"},
	{Code: RateLimited, Status: stdhttp.StatusTooManyRequests, Message: "Rate limit exceeded"},
	{Code: InternalError, Status: stdhttp.StatusInternalServerError, Message: "Internal server error"},
	{Code: Unavailable, Status: stdhttp.StatusServiceUnavailable, Message: "Service unavailable"},
}

// ErrorDefinitions returns the built-in catalog used by response encoding.
// Router.ErrorDefinitions adds declared application errors. Contract exporters
// must consume these catalogs instead of copying status maps.
func ErrorDefinitions() []ErrorDefinition { return slices.Clone(errorDefinitions[:]) }

func (c ErrorCode) definition() (ErrorDefinition, bool) {
	for _, definition := range errorDefinitions {
		if definition.Code == c {
			return definition, true
		}
	}
	return ErrorDefinition{}, false
}

// Error returns a recognized built-in code, falling back to InternalError for unknown
// codes.
func (c ErrorCode) Error() string {
	if definition, ok := c.definition(); ok {
		return string(definition.Code)
	}
	return string(InternalError)
}

// WithCause retains an internal cause for errors.Is/errors.As without including
// its text in the public response or this error's ordinary formatting.
func (c ErrorCode) WithCause(cause error) error { return responseFailure(c, cause, nil) }

type responseError struct {
	decision bool
	code     ErrorCode
	cause    error
	issues   []contract.Issue
}

func responseFailure(code ErrorCode, cause error, issues []contract.Issue) error {
	decision := cause == nil
	if decision {
		cause = code
	}
	failure := &responseError{code: code, cause: cause, issues: issues, decision: decision}
	return safeerror.Owned(failure.Error(), failure)
}

type classifiedError interface {
	error
	httpErrorCode() ErrorCode
}

func (c ErrorCode) httpErrorCode() ErrorCode     { return c }
func (e responseError) httpErrorCode() ErrorCode { return e.code }

// Error returns the safe HTTP error code without formatting its cause.
func (e responseError) Error() string                     { return e.code.Error() }
func (e responseError) httpErrorIssues() []contract.Issue { return slices.Clone(e.issues) }

// Unwrap returns the underlying cause.
func (e responseError) Unwrap() error { return e.cause }

// Is reports whether target is the wrapped HTTP error code.
func (e responseError) Is(target error) bool { return target == e.code }

// FoundryDiagnostic contributes the public transport code to redacted diagnostics.
func (c ErrorCode) FoundryDiagnostic(seal errordiag.Seal) []fault.Attribute {
	if _, known := c.definition(); !seal.Valid() || !known {
		return nil
	}
	return []fault.Attribute{{Key: "http_code", Value: string(c)}}
}

// FoundryDiagnostic returns the code's framework-owned diagnostic attributes.
func (e responseError) FoundryDiagnostic(seal errordiag.Seal) []fault.Attribute {
	return e.code.FoundryDiagnostic(seal)
}

// ErrorResponse is Foundry's public HTTP failure DTO. Models and internal causes
// are never serialized into this envelope.
type ErrorResponse struct {
	// Status repeats the response's HTTP status in the body.
	Status int `json:"status"`
	// Code is the stable value a client branches on, sent as error_code.
	Code ErrorCode `json:"error_code"`
	// Message is public text for Code, translated when the application has a translation for the request's language.
	Message string `json:"message"`
	// RequestID is the request's ID for matching logs; it is omitted when the request has none.
	RequestID attribution.RequestID `json:"request_id,omitempty"`
	// Issues lists field-level failures of rejected input or validation; other errors omit it.
	Issues []contract.Issue `json:"issues,omitempty"`
	// IssuesTruncated is true when validation hit its issue limit, so Issues is not the complete list.
	IssuesTruncated bool `json:"issues_truncated,omitempty"`
}

func errorResponse(ctx context.Context, err error) (ErrorResponse, error) {
	payload, _, failure := classifyErrorResponse(ctx, err, false, nil, nil)
	return payload, failure
}

func classifyErrorResponse(ctx context.Context, err error, reads bool, presenter *errorPresenter, strict *strictResponse) (ErrorResponse, *DetailedError, error) {
	if strict != nil && err == strict.outcome && strict.outcome != nil {
		d := strict.outcome.definition
		return ErrorResponse{Status: d.Status, Code: d.Code, Message: d.Message, RequestID: RequestID(ctx)}, nil, nil
	}
	var details *DetailedError
	code := InternalError
	var custom *ErrorDefinition
	var issues []contract.Issue
	var truncated bool
	var presentationErr error
	// Preserve ordinary Go wrapping/joining while owning arbitrary As/Unwrap
	// methods. Classification never receives a writer, so callback failure
	// cannot leave a partially committed error response. Retain ownership until
	// inspection returns or exits, including custom methods calling Goexit.
	classificationErr := callback.Isolated("HTTP error classification", func() error {
		classified, found, complete := transportErrorAs[classifiedError](err)
		if !complete {
			return safeerror.NewFault(fault.Invalid, "HTTP error classification exceeded traversal bounds")
		}
		if found {
			code = classified.httpErrorCode()
			if bound, ok := classified.(interface{ detailedError() *DetailedError }); ok {
				details = bound.detailedError()
			}
			if declared, ok := classified.(interface {
				httpErrorDefinition() (ErrorDefinition, bool)
			}); ok {
				if definition, valid := declared.httpErrorDefinition(); valid && definition.Code == code {
					custom = &definition
				}
			}
			if detailed, ok := classified.(interface{ httpErrorIssues() []contract.Issue }); ok {
				issues = detailed.httpErrorIssues()
			}
		} else {
			rejected, found, complete := transportErrorAs[*validation.Errors](err)
			if !complete {
				return safeerror.NewFault(fault.Invalid, "HTTP validation error classification exceeded traversal bounds")
			}
			if found {
				code = ValidationFailed
				issues, truncated = rejected.Issues(), rejected.Truncated()
				if presenter != nil {
					localized, failure := rejected.Localize(ctx, presenter.catalog, presenter.locale)
					if failure != nil {
						presentationErr = failure
					} else {
						issues = localized.Issues()
					}
				}
			} else if mapped, found := authenticationCode(err); found {
				code = mapped
			} else if databaseUnavailable(err, reads) {
				code = Unavailable
			}
		}
		return nil
	})
	if classificationErr != nil {
		code = InternalError
		custom = nil
		details = nil
		issues = nil
		truncated = false
	}
	if custom == nil {
		details = nil
	}
	definition, valid := code.definition()
	if custom != nil {
		if strict.allowsError(ctx, *custom) && (custom.DetailsType == "" || details != nil && details.encode != nil && allowsErrorDetails(ctx, details)) {
			definition, valid = *custom, true
		} else {
			valid = false
			classificationErr = safeerror.NewFault(fault.Invalid, "endpoint returned an undeclared HTTP error")
		}
	}
	if !valid {
		definition, _ = InternalError.definition()
		details = nil
		issues = nil
		truncated = false
	}
	payload := ErrorResponse{Status: definition.Status, Code: definition.Code, Message: definition.Message, RequestID: RequestID(ctx), Issues: issues, IssuesTruncated: truncated}
	if classificationErr == nil {
		classificationErr = presentationErr
	}
	return payload, details, classificationErr
}

// WriteError sends the active operation’s error representation to a fresh response.
// A strict operation uses its prepared policy body when the writer lookup finds
// its owner. The lookup inspects at most 64 writers through Unwrap. Exhausting
// that bound selects the shared JSON envelope. Call it
// before writing status/body; a response already sent cannot be replaced. Nil
// errors are rejected. Internal causes are retained by their originating error,
// never exposed in JSON. Raw handlers may use this explicit transport adapter.
// Classification contains custom error methods; panic or Goexit becomes a safe
// internal response before headers or body are written. A failed retry lookup
// retains the selected response and omits its hint. Error methods must terminate
// and be safe for concurrent classification calls. Each
// search is bounded to 256 nodes and 64 nested levels; exhausted classification
// becomes InternalError, while an exhausted retry lookup omits Retry-After.
func WriteError(w stdhttp.ResponseWriter, r *stdhttp.Request, err error) error {
	if w == nil || r == nil || err == nil {
		return safeerror.NewFault(fault.Invalid, "HTTP error response requires a writer, request and error")
	}
	return writeError(w, r, err, "", nil)
}

func writeError(w stdhttp.ResponseWriter, r *stdhttp.Request, err error, challenge string, strict *strictResponse) error {
	// The error is the matched route's final response: response wrappers
	// deliver it even after the route's deadline, unless the client left.
	completeRoute(r.Context())
	var presenter *errorPresenter
	var presenterErr error
	if strict == nil {
		presenter, strict, presenterErr = findErrorPresenter(w)
	}
	if strict != nil {
		strict.beginFailure()
	}
	if presenterErr != nil {
		logRouteFailure(r, "HTTP message presenter lookup failed", presenterErr)
	}
	reads := r.Method == stdhttp.MethodGet || r.Method == stdhttp.MethodHead
	payload, detailed, classificationErr := classifyErrorResponse(r.Context(), err, reads, presenter, strict)
	var body []byte
	var preparationErr error
	if strict == nil {
		body, payload, preparationErr = prepareErrorResponse(r.Context(), payload, detailed, presenter)
	}
	if preparationErr != nil {
		err = preparationErr
	}
	if classificationErr != nil {
		logRouteFailure(r, "HTTP error classification failed", classificationErr)
	}
	if payload.Status >= 500 {
		reportServerFailure(r, payload, err, errordiag.Describe)
	}
	if strict == nil && body == nil {
		var encodeErr error
		body, encodeErr = json.Marshal(payload)
		if encodeErr != nil {
			return safeerror.WrapFault(fault.Internal, "HTTP error response could not be encoded", encodeErr)
		}
	}
	// Clear representation-specific headers a decoder or handler may have set
	// before failing. Preserve correlation, cookies, CORS and other policy headers.
	header := w.Header()
	clearResponseRepresentation(header)
	if strict != nil {
		header.Del("Location")
		if payload.Status != stdhttp.StatusMethodNotAllowed {
			header.Del("Allow")
		}
		header.Del(wwwAuthenticateHeader)
		if challenge != "" && payload.Code == Unauthenticated {
			header.Set(wwwAuthenticateHeader, challenge)
		}
		if payload.Status == stdhttp.StatusInternalServerError {
			header.Del("Retry-After")
		}
	}
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	if presenter != nil {
		header.Set("Content-Language", string(presenter.locale))
		appendVary(header, "Accept-Language")
	}
	header.Set("X-Content-Type-Options", "nosniff")
	if payload.Code == RateLimited {
		if retryErr := rateLimitedHeaders(header, err); retryErr != nil {
			logRouteFailure(r, "HTTP lockout retry classification failed", retryErr)
		}
	}
	if payload.Code == Unavailable && header.Get("Retry-After") == "" {
		var overloaded bool
		failure := callback.Isolated("HTTP overload retry classification", func() error {
			overloaded = transportErrorIs(err, fault.Overloaded)
			return nil
		})
		if failure != nil {
			logRouteFailure(r, "HTTP overload retry classification failed", failure)
		} else if overloaded {
			// Capacity waits already queued this request; a short retry is useful.
			header.Set("Retry-After", "1")
		}
	}
	if strict != nil {
		if outcome := strict.outcome; outcome != nil && err == outcome && outcome.retry > 0 && outcome.retry <= maxIdempotencyRetry {
			header.Set("Retry-After", rateLimitSeconds(outcome.retry))
		}
	} else if payload.Code == IdempotencyInProgress.definition.Code || payload.Code == IdempotencyCapacity.definition.Code || payload.Code == IdempotencyUnavailable.definition.Code {
		var retry time.Duration
		failure := callback.Isolated("HTTP idempotency retry classification", func() error {
			rejected, found, complete := transportErrorAs[*idempotencyRetryError](err)
			if !complete {
				return safeerror.NewFault(fault.Invalid, "HTTP idempotency retry classification exceeded traversal bounds")
			}
			if found && rejected.retry > 0 && rejected.retry <= maxIdempotencyRetry {
				retry = rejected.retry
			}
			return nil
		})
		if failure != nil {
			logRouteFailure(r, "HTTP idempotency retry classification failed", failure)
		} else if retry > 0 {
			header.Set("Retry-After", rateLimitSeconds(retry))
		}
	}
	if payload.RequestID == "" {
		header.Del(RequestIDHeader)
	} else {
		header.Set(RequestIDHeader, string(payload.RequestID))
	}
	if payload.Code == PayloadTooLarge && r.ProtoMajor == 1 {
		// A declared oversized body may not have been sent yet (100-continue).
		// Avoid draining it before delivering the rejection on HTTP/1.x.
		header.Set("Connection", "close")
	}
	if strict != nil {
		return strict.writeBody(w, r, payload.Status, payload.Code)
	}
	recordErrorCode(r.Context(), payload.Code)
	w.WriteHeader(payload.Status)
	if r.Method == stdhttp.MethodHead {
		return nil
	}
	_, writeErr := w.Write(append(body, '\n'))
	if writeErr != nil {
		return safeerror.WrapFault(fault.Internal, "HTTP error response could not be written", writeErr)
	}
	return nil
}

func clearResponseRepresentation(header stdhttp.Header) {
	for name := range header {
		canonical := stdhttp.CanonicalHeaderKey(name)
		switch canonical {
		case "Content-Type", "Content-Length", "Content-Encoding", "Accept-Ranges", "Content-Disposition", "Content-Range", "Content-Location", "Content-Language", "Content-Md5", "Content-Digest", "Repr-Digest", "Digest", "Etag", "Last-Modified", "Trailer", "Transfer-Encoding":
			delete(header, name)
		default:
			if strings.HasPrefix(name, stdhttp.TrailerPrefix) {
				delete(header, name)
			}
		}
	}
}
