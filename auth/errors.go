// Package auth provides model-first authentication and typed authorization.
// Credential strategies verify identity; providers load current models. Neither
// serialized attribution nor a model reference is evidence of authentication.
package auth

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Code is a transport-independent, stable authentication failure.
type Code string

const (
	// Unauthenticated is returned when credentials are missing, invalid or no longer resolve to an eligible subject.
	Unauthenticated Code = "unauthenticated"
	// Forbidden is returned when the caller is identified but not allowed the operation, such as a denied policy or a requested token scope beyond the binding's allowed scopes.
	Forbidden Code = "forbidden"
	// MFARequired is returned by a guard when the presented credential still owes its second factor. Complete
	// the MFA challenge to obtain a full credential. HTTP answers it with 403 mfa_required.
	MFARequired Code = "mfa_required"
	// CredentialLimit rejects issuing another session/token when the subject's
	// active-credential cap is reached under a reject-new policy. It is a client
	// conflict (revoke an existing credential), not a server failure.
	CredentialLimit Code = "credential_limit"
	// ConfirmationRequired rejects a sensitive operation until the current
	// session recently re-entered its password.
	ConfirmationRequired Code = "password_confirmation_required"
	// ImpersonationForbidden rejects an operation that an impersonated session
	// must not perform, such as changing credentials or starting another
	// impersonation. HTTP answers it with 403 forbidden, but errors.Is does not
	// match it against Forbidden.
	ImpersonationForbidden Code = "impersonation_forbidden"
)

// Error returns the authentication error code text.
func (c Code) Error() string { return string(c) }

// WithCause retains diagnostic identity without formatting credential details.
func (c Code) WithCause(cause error) error {
	if cause == nil {
		cause = c
	}
	failure := &failure{code: c, cause: cause}
	switch c {
	case Unauthenticated, Forbidden, MFARequired, CredentialLimit, ConfirmationRequired, ImpersonationForbidden:
		return safeerror.Owned(failure.Error(), failure)
	default:
		return failure
	}
}

type failure struct {
	code  Code
	cause error
}

// Error returns the code without formatting the cause.
func (e *failure) Error() string { return e.code.Error() }

// Unwrap returns the underlying cause.
func (e *failure) Unwrap() error { return e.cause }

// Is reports whether target is the authentication error code.
func (e *failure) Is(target error) bool { return target == e.code }
func operationFailure(err error) error {
	if err == nil {
		return nil
	}
	return safeerror.WrapFailure(fault.Internal, "authentication operation failed", err)
}
