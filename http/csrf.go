package http

import (
	stdhttp "net/http"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// CSRFMiddlewareID identifies the CSRF middleware. A configured application refuses a cookie-authenticated
// route without its own origin protection unless this middleware is global or on the route.
const CSRFMiddlewareID MiddlewareID = "foundry.csrf"

// CSRFConfig lists exact additional origins trusted to submit browser requests.
// Zero configuration trusts only same-origin requests. Unsafe requests without
// Fetch Metadata or Origin evidence fail closed. Configure bearer API routes
// separately; CORS permission does not automatically grant CSRF trust.
type CSRFConfig struct {
	// TrustedOrigins lists exact HTTP(S) origins, besides the request's own, that may send unsafe requests.
	// At most 256; "null" and repeats are refused.
	TrustedOrigins []Origin `config:",json"`
}

// Validate checks that the CSRF configuration can be compiled.
func (c CSRFConfig) Validate() error { _, err := compileCSRF(c); return err }

type csrfPolicy struct {
	native  *stdhttp.CrossOriginProtection
	trusted map[Origin]bool
}

func compileCSRF(c CSRFConfig) (csrfPolicy, error) {
	if len(c.TrustedOrigins) > maxPublicOrigins {
		return csrfPolicy{}, safeerror.NewFault(fault.Invalid, "too many CSRF trusted origins")
	}
	p := csrfPolicy{native: stdhttp.NewCrossOriginProtection(), trusted: make(map[Origin]bool, len(c.TrustedOrigins))}
	for _, input := range c.TrustedOrigins {
		origin, err := ParseOrigin(string(input))
		if err != nil || origin == NullOrigin {
			return csrfPolicy{}, safeerror.NewFault(fault.Invalid, "CSRF trust requires an HTTP(S) origin")
		}
		if p.trusted[origin] {
			return csrfPolicy{}, safeerror.NewFault(fault.Duplicate, "CSRF trusted origin is repeated")
		}
		p.trusted[origin] = true
		if err := p.native.AddTrustedOrigin(string(origin)); err != nil {
			return csrfPolicy{}, safeerror.WrapFault(fault.Invalid, "invalid CSRF trusted origin", err)
		}
	}
	return p, nil
}
func safeBrowserMethod(method string) bool {
	return method == stdhttp.MethodGet || method == stdhttp.MethodHead || method == stdhttp.MethodOptions
}

// CSRF uses Go's native cross-origin checks, bounded header parsing, and a
// scheme-aware Origin fallback. It preserves the native response writer. Run
// TrustedProxy first when the public scheme/host is supplied by a trusted edge.
func CSRF(config CSRFConfig) Middleware {
	policy, err := compileCSRF(config)
	return defineReplayMiddleware(CSRFMiddlewareID, func(next stdhttp.Handler) (stdhttp.Handler, error) {
		if err != nil {
			return nil, err
		}
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			csrfVary(w.Header(), r)
			if err := policy.check(r); err != nil {
				writeRoutingError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		}), nil
	})
}

// csrfVary records the request fields that decided an unsafe request. Safe
// methods are never checked, so their cacheable responses do not vary on them.
func csrfVary(header stdhttp.Header, r *stdhttp.Request) {
	if r != nil && !safeBrowserMethod(r.Method) {
		appendVary(header, "Sec-Fetch-Site", "Origin")
	}
}
func (p csrfPolicy) check(r *stdhttp.Request) error {
	if r == nil || p.native == nil {
		return safeerror.NewFault(fault.Invalid, "CSRF requires a policy and request")
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	if safeBrowserMethod(r.Method) {
		return nil
	}
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if len(origins) > 1 || len(sites) > 1 {
		return Forbidden.WithCause(nil)
	}
	var site string
	if len(sites) == 1 {
		site = sites[0]
		switch site {
		case "same-origin", "same-site", "cross-site", "none":
		default:
			return Forbidden.WithCause(nil)
		}
	}
	var origin Origin
	if len(origins) == 1 {
		var err error
		origin, err = ParseOrigin(origins[0])
		if err != nil || origin == NullOrigin {
			return Forbidden.WithCause(nil)
		}
	}
	if site == "" && origin == "" {
		return Forbidden.WithCause(nil)
	}
	target, err := requestOrigin(r)
	if err != nil {
		return Forbidden.WithCause(err)
	}
	// The standard library's legacy fallback compares only hosts. Enforce scheme
	// as well and reject contradictory Origin evidence even with Fetch Metadata.
	if origin != "" && origin != target && !p.trusted[origin] {
		return Forbidden.WithCause(nil)
	}
	// The native check reads only these fields; a minimal header avoids cloning
	// every request header on each unsafe request.
	request := *r
	request.Header = make(stdhttp.Header, 2)
	if site != "" {
		request.Header["Sec-Fetch-Site"] = []string{site}
	}
	if origin != "" {
		request.Header["Origin"] = []string{string(origin)}
	}
	_, request.Host, _ = strings.Cut(string(target), "://")
	if err := p.native.Check(&request); err != nil {
		return Forbidden.WithCause(err)
	}
	return nil
}
