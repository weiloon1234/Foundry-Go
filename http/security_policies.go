package http

import (
	"strconv"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// FramePolicy selects the supported X-Frame-Options policy. Zero omits the
// header; use the default configuration to select FrameDeny explicitly.
type FramePolicy string

const (
	// FrameDeny forbids every page, of the same origin too, from showing the response in a frame.
	FrameDeny FramePolicy = "DENY"
	// FrameSameOrigin lets only pages of the same origin show the response in a frame.
	FrameSameOrigin FramePolicy = "SAMEORIGIN"
)

// Validate accepts an omitted, deny or same-origin frame policy.
func (p FramePolicy) Validate() error {
	switch p {
	case "", FrameDeny, FrameSameOrigin:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "unsupported frame policy")
}

// ReferrerPolicy selects a single standard Referrer-Policy token. Zero omits
// the header. The type remains distinct from frame and custom-header values.
type ReferrerPolicy string

const (
	// ReferrerNoReferrer sends no Referer header.
	ReferrerNoReferrer ReferrerPolicy = "no-referrer"
	// ReferrerNoReferrerWhenDowngrade sends the full URL, but nothing from HTTPS to HTTP.
	ReferrerNoReferrerWhenDowngrade ReferrerPolicy = "no-referrer-when-downgrade"
	// ReferrerSameOrigin sends the full URL to the same origin and nothing elsewhere.
	ReferrerSameOrigin ReferrerPolicy = "same-origin"
	// ReferrerOrigin sends only the origin, never the path or query, to every destination.
	ReferrerOrigin ReferrerPolicy = "origin"
	// ReferrerStrictOrigin sends only the origin, and nothing from HTTPS to HTTP.
	ReferrerStrictOrigin ReferrerPolicy = "strict-origin"
	// ReferrerOriginWhenCrossOrigin sends the full URL to the same origin and only the origin elsewhere.
	ReferrerOriginWhenCrossOrigin ReferrerPolicy = "origin-when-cross-origin"
	// ReferrerStrictOriginWhenCrossOrigin sends the full URL to the same origin, only the origin elsewhere,
	// and nothing from HTTPS to HTTP.
	ReferrerStrictOriginWhenCrossOrigin ReferrerPolicy = "strict-origin-when-cross-origin"
	// ReferrerUnsafeURL sends the full URL, with path and query, to every destination, even over HTTP.
	ReferrerUnsafeURL ReferrerPolicy = "unsafe-url"
)

// Validate accepts an omitted or supported referrer policy.
func (p ReferrerPolicy) Validate() error {
	switch p {
	case "", ReferrerNoReferrer, ReferrerNoReferrerWhenDowngrade, ReferrerSameOrigin, ReferrerOrigin, ReferrerStrictOrigin, ReferrerOriginWhenCrossOrigin, ReferrerStrictOriginWhenCrossOrigin, ReferrerUnsafeURL:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "unsupported referrer policy")
}

// HSTSPolicy is an explicit Strict-Transport-Security declaration. MaxAge must
// be a nonnegative whole number of seconds; zero asks browsers to remove a
// remembered policy. IncludeSubDomains and Preload are explicit choices.
// Preload only emits the directive; it does not enroll a domain in any list.
type HSTSPolicy struct {
	// MaxAge is sent as max-age: how long the browser reaches this host only over HTTPS.
	MaxAge time.Duration
	// IncludeSubDomains adds includeSubDomains, which applies the rule to every subdomain of the host.
	IncludeSubDomains bool
	// Preload adds the preload directive. It requires IncludeSubDomains and a MaxAge of at least 365 days.
	Preload bool
}

// Validate requires a nonnegative whole-second max age and enforces subdomain and
// one-year prerequisites for preload.
func (p HSTSPolicy) Validate() error {
	if p.MaxAge < 0 || p.MaxAge%time.Second != 0 {
		return safeerror.NewFault(fault.Invalid, "HSTS max age must be a nonnegative whole number of seconds")
	}
	if p.Preload && (!p.IncludeSubDomains || p.MaxAge < 365*24*time.Hour) {
		return safeerror.NewFault(fault.Invalid, "HSTS preload requires subdomains and at least one year of max age")
	}
	return nil
}

func (p HSTSPolicy) value() HeaderValue {
	text := "max-age=" + strconv.FormatInt(int64(p.MaxAge/time.Second), 10)
	if p.IncludeSubDomains {
		text += "; includeSubDomains"
	}
	if p.Preload {
		text += "; preload"
	}
	return HeaderValue(text)
}
