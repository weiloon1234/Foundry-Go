package http

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ErrorDeclaration is an immutable application failure with explicit public
// metadata. Return it directly as an ordinary Go error, or use WithCause to
// retain private diagnostic context. An invalid or zero declaration is never
// published; Validate and endpoint assembly report its configuration error.
type ErrorDeclaration struct{ definition ErrorDefinition }

// DefineError declares a stable code, error status (400–599), and static public
// message. The argument order is code, status, message: DefineError("note_locked",
// 409, "Note is locked."). The same value supplies runtime responses and endpoint metadata.
// Built-in codes are reserved. MessageDefinition enables localized messages.
func DefineError(code ErrorCode, status int, message string) ErrorDeclaration {
	return ErrorDeclaration{definition: ErrorDefinition{Code: code, Status: status, Message: message}}
}

const maxErrorMessageBytes = 16384

// Validate requires a semantic nonreserved code, a 4xx or 5xx status and a bounded
// public message.
func (d ErrorDeclaration) Validate() error {
	info := d.definition
	if !identifier.Semantic(string(info.Code)) || info.Status < 400 || info.Status > 599 ||
		len(info.Message) > maxErrorMessageBytes || strings.TrimSpace(info.Message) == "" ||
		!utf8.ValidString(info.Message) || strings.ContainsRune(info.Message, 0) {
		return safeerror.NewFault(fault.Invalid, "HTTP error requires a semantic code, error status and bounded public message")
	}
	if _, reserved := info.Code.definition(); reserved {
		return safeerror.NewFault(fault.Conflict, "built-in HTTP error codes cannot be redeclared")
	}
	return nil
}

// Description validates and returns a value snapshot. Editing it does not
// change this declaration or any already registered endpoint.
func (d ErrorDeclaration) Description() (ErrorDefinition, error) {
	if err := d.Validate(); err != nil {
		return ErrorDefinition{}, err
	}
	return d.definition, nil
}

// MessageDefinition returns the parameter-free catalog signature
// (http.error.<code>) that localizes this error's public message in
// locale-enabled HTTP applications. Register it with the application's message
// declarations and supply translations; locales without one keep the declared
// message. Code, status and endpoint metadata are unchanged.
func (d ErrorDeclaration) MessageDefinition() (i18n.MessageDefinition, error) {
	info, err := d.Description()
	if err != nil {
		return i18n.MessageDefinition{}, err
	}
	// A code near the identifier length bound cannot carry the key prefix.
	definition := i18n.MessageDefinition{Key: errorMessageKey(info.Code)}
	if err := definition.Validate(); err != nil {
		return i18n.MessageDefinition{}, err
	}
	return definition, nil
}

// Error returns the declaration's HTTP error code text.
func (d ErrorDeclaration) Error() string { return string(d.httpErrorCode()) }
func (d ErrorDeclaration) httpErrorCode() ErrorCode {
	if d.Validate() != nil {
		return InternalError
	}
	return d.definition.Code
}
func (d ErrorDeclaration) httpErrorDefinition() (ErrorDefinition, bool) {
	info, err := d.Description()
	return info, err == nil
}

// WithCause preserves errors.Is/errors.As and formats only the public code.
// Causes are never used as response messages or contract metadata.
func (d ErrorDeclaration) WithCause(cause error) error {
	return &declaredResponseError{ErrorDeclaration: d, cause: cause}
}

type declaredResponseError struct {
	ErrorDeclaration
	cause error
}

// Unwrap returns the underlying cause.
func (e *declaredResponseError) Unwrap() error { return e.cause }

// Is reports whether target is the wrapped error declaration.
func (e *declaredResponseError) Is(target error) bool { return target == e.ErrorDeclaration }

func endpointErrorDefinitions[P, Q, B, R any](e Endpoint[P, Q, B, R]) ([]ErrorDefinition, error) {
	return declaredErrorDefinitions(declaredErrors(e.errors, e.translations), e.route.spec.Method, e.limits.Response)
}

func declaredErrorDefinitions(declarations []errorDeclaration, method Method, limits contract.JSONLimits) ([]ErrorDefinition, error) {
	definitions := make([]ErrorDefinition, 0, len(declarations))
	seen := make(map[ErrorCode]bool, len(declarations))
	for _, declaration := range declarations {
		definition, err := declaration.description()
		if err != nil {
			return nil, err
		}
		if seen[definition.Code] {
			return nil, safeerror.NewFault(fault.Duplicate, "endpoint error code is already declared")
		}
		if declaration.details != nil && method == HEAD {
			return nil, safeerror.NewFault(fault.Invalid, "HEAD endpoints cannot declare HTTP error details")
		}
		if declaration.details != nil {
			if err := validateErrorDetailsLimits(declaration, limits); err != nil {
				return nil, err
			}
		}
		seen[definition.Code] = true
		definitions = append(definitions, definition)
	}
	return definitions, nil
}

func (strict *strictResponse) allowsError(ctx context.Context, definition ErrorDefinition) bool {
	if strict != nil {
		return slices.Contains(strict.direct, definition)
	}
	return allowsError(ctx, definition)
}

func allowsError(ctx context.Context, definition ErrorDefinition) bool {
	state, matched := ctx.Value(matchedRouteKey{}).(*matchedRoute)
	if !matched || state == nil || !state.typed {
		return definition.DetailsType == ""
	} // Explicit raw transport has no typed endpoint contract.
	return slices.Contains(state.errors, definition)
}

// ErrorDefinitions returns all built-in and declared application failures in
// code order. Conflicting declarations are rejected when the router is built.
// This snapshot and EndpointInfo.Errors share the actual response declarations.
func (r *Router) ErrorDefinitions() []ErrorDefinition {
	if r == nil {
		return nil
	}
	return slices.Clone(r.errors)
}

func (r *RouteRegistration) attachErrors(declarations []errorDeclaration, method Method, limits contract.JSONLimits) {
	if r.err != nil {
		return
	}
	r.errors, r.err = declaredErrorDefinitions(declarations, method, limits)
	if r.err != nil {
		return
	}
	for _, declaration := range declarations {
		if declaration.details != nil {
			if r.errorDetails == nil {
				r.errorDetails = make(map[ErrorCode]*errorDetails)
			}
			r.errorDetails[declaration.definition.Code] = declaration.details
		}
	}
	r.responseLimits = limits
}
