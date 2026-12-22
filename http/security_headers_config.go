package http

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// SecurityHeadersConfig declares response defaults before the next handler.
// Start with DefaultSecurityHeadersConfig. Zero emits no headers. HSTS is opt-in
// and applies to native TLS or a scheme validated by preceding TrustedProxy
// middleware. Arbitrary forwarding headers are ignored. Extra is an explicit native-header
// extension and does not validate arbitrary header-specific languages.
//
// CrossOriginOpener, CrossOriginEmbedder and CrossOriginResource emit the
// Cross-Origin-*-Policy headers; Permissions emits a typed Permissions-Policy.
// All four are opt-in and omitted when zero. Extra cannot repeat a header that a
// typed field emits.
type SecurityHeadersConfig struct {
	// NoSniff sends X-Content-Type-Options: nosniff, so browsers do not guess another content type.
	NoSniff bool
	// Frame sends X-Frame-Options; empty omits it.
	Frame FramePolicy
	// Referrer sends Referrer-Policy; empty omits it.
	Referrer ReferrerPolicy
	// HSTS sends Strict-Transport-Security on requests that IsSecure accepts; unset omits it.
	HSTS value.Optional[HSTSPolicy]
	// DisableLegacyXSSFilter sends X-Xss-Protection: 0, which turns off the old browser XSS filter.
	DisableLegacyXSSFilter bool
	// CrossOriginOpener sends Cross-Origin-Opener-Policy; empty omits it.
	CrossOriginOpener CrossOriginOpenerPolicy
	// CrossOriginEmbedder sends Cross-Origin-Embedder-Policy; empty omits it.
	CrossOriginEmbedder CrossOriginEmbedderPolicy
	// CrossOriginResource sends Cross-Origin-Resource-Policy; empty omits it.
	CrossOriginResource CrossOriginResourcePolicy
	// Permissions builds the Permissions-Policy header from at most 64 directives with distinct features;
	// empty omits it.
	Permissions []PermissionDirective
	// Extra adds up to 64 other response headers. It cannot repeat a header that a typed field emits, and the
	// nosniff, frame, referrer, HSTS, XSS-filter, framing and hop-by-hop headers are always refused. All
	// security headers together are limited to 32 KiB.
	Extra []ResponseHeader
}

// DefaultSecurityHeadersConfig returns independent response defaults. HSTS is
// omitted until explicitly configured; no subdomains or preload are implicit.
func DefaultSecurityHeadersConfig() SecurityHeadersConfig {
	return SecurityHeadersConfig{NoSniff: true, Frame: FrameDeny, Referrer: ReferrerStrictOriginWhenCrossOrigin, DisableLegacyXSSFilter: true}
}

// Validate checks that security header policies can be compiled.
func (c SecurityHeadersConfig) Validate() error { _, err := compileSecurityHeaders(c); return err }

const maxSecurityExtraHeaders = 64
const maxSecurityHeaderBytes = 32 << 10

type securityHeaderPolicy struct {
	headers   []ResponseHeader
	hsts      HeaderValue
	writeHSTS bool
}

func compileSecurityHeaders(c SecurityHeadersConfig) (securityHeaderPolicy, error) {
	if err := c.Frame.Validate(); err != nil {
		return securityHeaderPolicy{}, err
	}
	if err := c.Referrer.Validate(); err != nil {
		return securityHeaderPolicy{}, err
	}
	if len(c.Extra) > maxSecurityExtraHeaders {
		return securityHeaderPolicy{}, safeerror.NewFault(fault.Invalid, "security headers exceed their declaration bound")
	}
	p := securityHeaderPolicy{}
	if c.NoSniff {
		p.headers = append(p.headers, ResponseHeader{"X-Content-Type-Options", "nosniff"})
	}
	if c.Frame != "" {
		p.headers = append(p.headers, ResponseHeader{"X-Frame-Options", HeaderValue(c.Frame)})
	}
	if c.Referrer != "" {
		p.headers = append(p.headers, ResponseHeader{"Referrer-Policy", HeaderValue(c.Referrer)})
	}
	if c.DisableLegacyXSSFilter {
		p.headers = append(p.headers, ResponseHeader{"X-Xss-Protection", "0"})
	}
	for _, err := range []error{c.CrossOriginOpener.Validate(), c.CrossOriginEmbedder.Validate(), c.CrossOriginResource.Validate()} {
		if err != nil {
			return securityHeaderPolicy{}, err
		}
	}
	if c.CrossOriginOpener != "" {
		p.headers = append(p.headers, ResponseHeader{"Cross-Origin-Opener-Policy", HeaderValue(c.CrossOriginOpener)})
	}
	if c.CrossOriginEmbedder != "" {
		p.headers = append(p.headers, ResponseHeader{"Cross-Origin-Embedder-Policy", HeaderValue(c.CrossOriginEmbedder)})
	}
	if c.CrossOriginResource != "" {
		p.headers = append(p.headers, ResponseHeader{"Cross-Origin-Resource-Policy", HeaderValue(c.CrossOriginResource)})
	}
	if len(c.Permissions) != 0 {
		permissions, err := compilePermissionsPolicy(c.Permissions)
		if err != nil {
			return securityHeaderPolicy{}, err
		}
		p.headers = append(p.headers, ResponseHeader{"Permissions-Policy", permissions})
	}
	if hsts, present := c.HSTS.Get(); present {
		if err := hsts.Validate(); err != nil {
			return securityHeaderPolicy{}, err
		}
		p.hsts = hsts.value()
		p.writeHSTS = true
	}
	seen := make(map[string]bool)
	size := len(p.hsts)
	if p.writeHSTS {
		size += len("Strict-Transport-Security") + 4
	}
	for _, header := range p.headers {
		seen[strings.ToLower(string(header.Name))] = true
		size += len(header.Name) + len(header.Value) + 4
	}
	if size > maxSecurityHeaderBytes {
		return securityHeaderPolicy{}, safeerror.NewFault(fault.Invalid, "security headers exceed their byte bound")
	}
	for _, header := range c.Extra {
		if err := header.Validate(); err != nil {
			return securityHeaderPolicy{}, err
		}
		name, _ := header.Name.Canonical()
		key := strings.ToLower(string(name))
		if reservedSecurityHeader(key) {
			return securityHeaderPolicy{}, safeerror.NewFault(fault.Invalid, "custom security headers cannot replace typed policy or HTTP framing headers")
		}
		if seen[key] {
			return securityHeaderPolicy{}, safeerror.NewFault(fault.Duplicate, "custom security header is repeated")
		}
		seen[key] = true
		size += len(name) + len(header.Value) + 4
		if size > maxSecurityHeaderBytes {
			return securityHeaderPolicy{}, safeerror.NewFault(fault.Invalid, "security headers exceed their byte bound")
		}
		p.headers = append(p.headers, ResponseHeader{name, header.Value})
	}
	return p, nil
}

func reservedSecurityHeader(name string) bool {
	switch name {
	case "x-content-type-options", "x-frame-options", "referrer-policy", "strict-transport-security", "x-xss-protection",
		"content-length", "transfer-encoding", "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "upgrade":
		return true
	}
	return false
}
