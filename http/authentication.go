package http

import (
	"context"
	stdhttp "net/http"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// CredentialSource snapshots one transport input into a named secret. Sources
// never inspect URLs, request bodies, models, or serialized attribution.
type CredentialSource struct {
	name        auth.CredentialName
	info        CredentialInfo
	challenge   string
	validate    func() error
	read        func(*stdhttp.Request) (value.Optional[secret.String], error)
	unprotected bool
}

// WithoutOriginProtection explicitly opts a cookie source out of the origin/CSRF
// requirement enforced by NewAuthentication. Use it only when another layer owns
// cross-site protection (for example a WebSocket upgrade that validates Origin,
// or routes that never change state). Bearer sources are unaffected.
func (s CredentialSource) WithoutOriginProtection() CredentialSource {
	s.unprotected = true
	return s
}

// BearerCredential accepts exactly one Authorization field with the Bearer
// scheme and a bounded RFC 6750 token. Repeated/malformed values are rejected;
// a missing field is absent. A query-string token is never a fallback.
func BearerCredential(name auth.CredentialName) CredentialSource {
	const header = authorizationHeader
	return CredentialSource{name: name, info: CredentialInfo{Source: name, Kind: BearerCredentialKind, Name: header}, challenge: "Bearer", read: func(r *stdhttp.Request) (value.Optional[secret.String], error) {
		values := r.Header.Values(header)
		if len(values) == 0 {
			return value.Optional[secret.String]{}, nil
		}
		if len(values) != 1 || len(values[0]) > auth.MaxCredentialBytes+7 {
			return value.Optional[secret.String]{}, auth.Unauthenticated.WithCause(nil)
		}
		scheme, token, ok := strings.Cut(values[0], " ")
		token = strings.TrimLeft(token, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || !bearerToken(token) {
			return value.Optional[secret.String]{}, auth.Unauthenticated.WithCause(nil)
		}
		return value.Set(secret.New(token)), nil
	}}
}
func bearerToken(token string) bool {
	if len(token) == 0 || len(token) > auth.MaxCredentialBytes {
		return false
	}
	padding := false
	for i := range len(token) {
		c := token[i]
		if c == '=' {
			if i == 0 {
				return false
			}
			padding = true
			continue
		}
		if padding || !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/", rune(c))) {
			return false
		}
	}
	return true
}

// CookieCredential reuses a typed secret cookie's bounded parser, duplicate
// detection and configuration. Cookie values still require strategy verification;
// parsing is not authentication. Browsers attach cookies to cross-site requests,
// so NewAuthentication rejects a cookie source unless NewCookieAuthentication
// (or a browser-session adapter) supplies origin/CSRF protection or the source
// explicitly opts out with WithoutOriginProtection.
func CookieCredential(name auth.CredentialName, cookie Cookie[secret.String]) CredentialSource {
	return CredentialSource{name: name, info: CredentialInfo{Source: name, Kind: CookieCredentialKind, Name: string(cookie.Name())}, validate: cookie.Validate, read: cookie.Read}
}

// SecretCookie is an explicit credential transport codec: values stay redacted
// in Go and are revealed only when Cookie.Set emits the actual Set-Cookie value.
func SecretCookie() CookieCodec[secret.String] { return credentialCookieCodec{} }

type credentialCookieCodec struct{}

// Parse wraps cookie text as a secret without verifying credentials.
func (credentialCookieCodec) Parse(text string) (secret.String, error) { return secret.New(text), nil }

// Format explicitly reveals the secret for cookie transport.
func (credentialCookieCodec) Format(v secret.String) (string, error) { return v.Reveal(), nil }

// Authentication composes one registry and immutable HTTP input declarations.
// Each accepted request gets a fresh scope; callbacks finish before its cleanup.
// Construction performs no I/O and does not start a session/token service.
// Cookie sources are secure by default: see CookieCredential.
type Authentication struct {
	browser  *browserSessionAdapter
	csrf     *csrfPolicy
	registry *auth.Registry
	sources  []CredentialSource
}

// NewAuthentication binds credential sources to a registry, rejecting cookie sources
// without origin protection unless explicitly opted out.
func NewAuthentication(registry *auth.Registry, sources ...CredentialSource) (*Authentication, error) {
	for _, source := range sources {
		if source.info.Kind == CookieCredentialKind && !source.info.OriginProtection && !source.unprotected {
			return nil, safeerror.NewFault(fault.Invalid, "cookie credentials require NewCookieAuthentication origin/CSRF protection or an explicit WithoutOriginProtection opt-out")
		}
	}
	return newAuthentication(registry, sources)
}
func newAuthentication(registry *auth.Registry, sources []CredentialSource) (*Authentication, error) {
	if err := registry.Validate(); err != nil {
		return nil, err
	}
	if len(sources) > auth.MaxCredentials {
		return nil, safeerror.NewFault(fault.Invalid, "too many HTTP credential sources")
	}
	seen := make(map[auth.CredentialName]bool, len(sources))
	for _, source := range sources {
		if !identifier.Semantic(string(source.name)) || source.read == nil {
			return nil, safeerror.NewFault(fault.Invalid, "invalid HTTP credential source")
		}
		if seen[source.name] {
			return nil, safeerror.NewFault(fault.Duplicate, "HTTP credential source is repeated")
		}
		seen[source.name] = true
		if source.validate != nil {
			if err := source.validate(); err != nil {
				return nil, err
			}
		}
	}
	return &Authentication{registry: registry, sources: slices.Clone(sources)}, nil
}
func (a *Authentication) validate() error {
	if a == nil {
		return safeerror.NewFault(fault.Invalid, "HTTP authentication requires an adapter")
	}
	return a.registry.Validate()
}
func (a *Authentication) inputs(r *stdhttp.Request) (auth.Credentials, error) {
	var items []auth.Credential
	var credentials auth.Credentials
	// Every source is one of this package, and a cookie contains its codec itself.
	err := callback.Invoke("HTTP credential extraction", func() error {
		for _, source := range a.sources {
			if err := r.Context().Err(); err != nil {
				return err
			}
			input, err := source.read(r)
			if err != nil {
				return err
			}
			if credential, ok := input.Get(); ok {
				items = append(items, auth.Credential{Name: source.name, Secret: credential})
			}
		}
		var err error
		credentials, err = auth.NewCredentials(items...)
		return err
	})
	if err != nil {
		return auth.Credentials{}, safeerror.WrapFailure(fault.Internal, "HTTP credential extraction failed", err)
	}
	return credentials, nil
}
func (a *Authentication) middleware(source auth.CredentialName, resolve func(context.Context) (context.Context, error)) Middleware {
	return a.credentialsMiddleware(source, resolve, a.inputs, true)
}

func (a *Authentication) credentialsMiddleware(source auth.CredentialName, resolve func(context.Context) (context.Context, error), inputs func(*stdhttp.Request) (auth.Credentials, error), transport bool) Middleware {
	return presentationAwareMiddleware("foundry.authentication", func(next stdhttp.Handler, hasStrict bool) (stdhttp.Handler, error) {
		if err := a.validate(); err != nil {
			return nil, err
		}
		var handler stdhttp.Handler = stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			for _, input := range a.sources {
				if transport && input.info.Kind == CookieCredentialKind {
					privateCookieResponse(w.Header())
					break
				}
			}
			if transport && a.csrf != nil {
				csrfVary(w.Header(), r)
				if err := a.csrf.check(r); err != nil {
					writeRoutingError(w, r, err)
					return
				}
			}
			credentials, err := inputs(r)
			if err != nil {
				a.writeCredentialFailure(w, r, source, err, transport, hasStrict)
				return
			}
			scope, err := a.registry.NewScope(r.Context(), credentials)
			if err != nil {
				a.writeCredentialFailure(w, r, source, err, transport, hasStrict)
				return
			}
			defer scope.Close()
			r = r.WithContext(scope.Context())
			ctx, err := resolve(r.Context())
			if err != nil {
				a.writeCredentialFailure(w, r, source, err, transport, hasStrict)
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
		if transport && a.browser != nil {
			handler = a.browser.wrap(handler)
		}
		return handler, nil
	})
}

// authenticationCode runs only inside an owned error-classification callback.
// Keep the mapping shared by public login errors and guarded transport errors.
func authenticationCode(err error) (ErrorCode, bool) {
	var locked, unavailable, unauthenticated, forbidden, mfa, timeout, overloaded, limited bool
	complete := walkTransportErrors(err, func(current error) bool {
		locked = errorgraph.Matches(current, lockout.Locked)
		if locked {
			return false
		}
		unavailable = unavailable || errorgraph.Matches(current, lockout.Unavailable)
		unauthenticated = unauthenticated || errorgraph.Matches(current, auth.Unauthenticated) || errorgraph.Matches(current, Unauthenticated) || errorgraph.Matches(current, lockout.Expired)
		forbidden = forbidden || errorgraph.Matches(current, auth.Forbidden) || errorgraph.Matches(current, auth.ConfirmationRequired) || errorgraph.Matches(current, auth.ImpersonationForbidden)
		limited = limited || errorgraph.Matches(current, auth.CredentialLimit)
		mfa = mfa || errorgraph.Matches(current, auth.MFARequired)
		timeout = timeout || errorgraph.Matches(current, context.Canceled) || errorgraph.Matches(current, context.DeadlineExceeded)
		overloaded = overloaded || errorgraph.Matches(current, fault.Overloaded)
		return true
	})
	if !complete {
		return "", false
	}
	switch {
	case locked:
		return RateLimited, true
	case unavailable, overloaded:
		return Unavailable, true
	case unauthenticated:
		return Unauthenticated, true
	case forbidden:
		return Forbidden, true
	case mfa:
		return MFARequired, true
	case limited:
		return Conflict, true
	case timeout:
		// An unclassified deadline or cancellation is the server's own budget
		// ending (or the client leaving). It is not a client error; a request
		// body that arrives too slowly is classified explicitly as RequestTimeout.
		return Unavailable, true
	default:
		return "", false
	}
}
func authenticationError(err error) error {
	result := err
	failed := callback.Isolated("HTTP authentication error classification", func() error {
		_, found, complete := transportErrorAs[classifiedError](err)
		if !complete {
			return safeerror.NewFault(fault.Invalid, "HTTP authentication error classification exceeded traversal bounds")
		}
		if found {
			return nil
		}
		if code, found := authenticationCode(err); found {
			result = code.WithCause(err)
		}
		return nil
	})
	if failed != nil {
		return InternalError.WithCause(failed)
	}
	return result
}

func (a *Authentication) hasSource(name auth.CredentialName) bool {
	for _, source := range a.sources {
		if source.name == name {
			return true
		}
	}
	return false
}

// AuthenticationInfo is inspection/client-contract metadata, never credential
// material. Guard/provider names come from the registered typed declaration.
type AuthenticationInfo struct {
	// Guard is the registered name of the guard that resolves the actor.
	Guard auth.GuardName `json:"guard"`
	// Provider is the name of the actor provider the guard loads its actor through.
	Provider auth.ProviderName `json:"provider"`
	// Optional is true when anonymous requests are admitted. Such a route has no scope or permission requirement.
	Optional bool `json:"optional"`
	// Credential says where the request carries the credential: the guard's configured source,
	// or the query ticket on a ticket route.
	Credential CredentialInfo `json:"credential"`
	// RequiredScopes lists access scopes the credential must all carry. It is empty when none is required
	// or when AnyOf holds the requirements.
	RequiredScopes []auth.AccessScopeName `json:"required_scopes,omitempty"`
	// RequiredPermissions lists permissions the actor must all pass. It is empty when none is required
	// or when AnyOf holds the requirements.
	RequiredPermissions []auth.PermissionName `json:"required_permissions,omitempty"`
	// AnyOf lists alternatives of which one must pass completely. It is nil unless the route declares http.AnyOf.
	AnyOf []GuardAlternativeInfo `json:"any_of,omitempty"`
}

func (a *Authentication) writeFailure(w stdhttp.ResponseWriter, r *stdhttp.Request, source auth.CredentialName, err error) {
	a.writeCredentialFailure(w, r, source, err, true, false)
}

func (a *Authentication) writeCredentialFailure(w stdhttp.ResponseWriter, r *stdhttp.Request, source auth.CredentialName, err error, challenge, hasStrict bool) {
	var strict *strictResponse
	if hasStrict {
		strict = writerPresentation(w)
	}
	if strict != nil {
		hint := ""
		if challenge {
			hint = a.sourceChallenge(source)
		}
		if err := writeError(w, r, err, hint, strict); err != nil {
			panic(stdhttp.ErrAbortHandler)
		}
		return
	}
	mapped := authenticationError(err)
	failure, _ := errorResponse(r.Context(), mapped)
	if challenge && failure.Code == Unauthenticated {
		if hint := a.sourceChallenge(source); hint != "" {
			w.Header().Set(wwwAuthenticateHeader, hint)
		}
	}
	_ = writeError(w, r, mapped, "", nil)
}

func (a *Authentication) sourceChallenge(source auth.CredentialName) string {
	for _, input := range a.sources {
		if input.name == source {
			return input.challenge
		}
	}
	return ""
}
