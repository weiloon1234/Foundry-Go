package http

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// CrossOriginOpenerPolicy selects Cross-Origin-Opener-Policy. Zero omits it.
// same-origin isolates the browsing context group from cross-origin popups and
// openers; OAuth or payment popups may need same-origin-allow-popups.
type CrossOriginOpenerPolicy string

const (
	// OpenerSameOrigin shares window references only with same-origin pages that send the same policy.
	OpenerSameOrigin CrossOriginOpenerPolicy = "same-origin"
	// OpenerSameOriginAllowPopups isolates like same-origin but keeps links to popups this page opens that do
	// not isolate themselves, as OAuth and payment popups need.
	OpenerSameOriginAllowPopups CrossOriginOpenerPolicy = "same-origin-allow-popups"
	// OpenerNoOpenerAllowPopups cuts the link to the opening window, even a same-origin one, unless it sends
	// the same value. The page can still open popups.
	OpenerNoOpenerAllowPopups CrossOriginOpenerPolicy = "noopener-allow-popups"
	// OpenerUnsafeNone states the browser default: no isolation from other windows.
	OpenerUnsafeNone CrossOriginOpenerPolicy = "unsafe-none"
)

// Validate accepts an omitted or supported cross-origin opener policy.
func (p CrossOriginOpenerPolicy) Validate() error {
	switch p {
	case "", OpenerSameOrigin, OpenerSameOriginAllowPopups, OpenerNoOpenerAllowPopups, OpenerUnsafeNone:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "unsupported cross-origin opener policy")
}

// CrossOriginEmbedderPolicy selects Cross-Origin-Embedder-Policy. Zero omits it.
// require-corp or credentialless, with an opener policy of same-origin, enables
// cross-origin isolation; every embedded resource must then opt in.
type CrossOriginEmbedderPolicy string

const (
	// EmbedderRequireCORP loads a cross-origin resource only when it opts in through CORP or CORS.
	EmbedderRequireCORP CrossOriginEmbedderPolicy = "require-corp"
	// EmbedderCredentialless loads cross-origin no-cors resources without CORP but requests them without cookies.
	EmbedderCredentialless CrossOriginEmbedderPolicy = "credentialless"
	// EmbedderUnsafeNone states the browser default: cross-origin resources load without opting in.
	EmbedderUnsafeNone CrossOriginEmbedderPolicy = "unsafe-none"
)

// Validate accepts an omitted or supported cross-origin embedder policy.
func (p CrossOriginEmbedderPolicy) Validate() error {
	switch p {
	case "", EmbedderRequireCORP, EmbedderCredentialless, EmbedderUnsafeNone:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "unsupported cross-origin embedder policy")
}

// CrossOriginResourcePolicy selects Cross-Origin-Resource-Policy, which limits
// which sites may load this response as a no-cors subresource. Zero omits it.
type CrossOriginResourcePolicy string

const (
	// ResourceSameOrigin lets only pages of the same origin load the response.
	ResourceSameOrigin CrossOriginResourcePolicy = "same-origin"
	// ResourceSameSite lets pages of the same site, including sibling subdomains, load the response.
	ResourceSameSite CrossOriginResourcePolicy = "same-site"
	// ResourceCrossOrigin lets pages of any site load the response.
	ResourceCrossOrigin CrossOriginResourcePolicy = "cross-origin"
)

// Validate accepts an omitted or supported cross-origin resource policy.
func (p CrossOriginResourcePolicy) Validate() error {
	switch p {
	case "", ResourceSameOrigin, ResourceSameSite, ResourceCrossOrigin:
		return nil
	}
	return safeerror.NewFault(fault.Invalid, "unsupported cross-origin resource policy")
}

// PermissionFeature names one Permissions-Policy feature. The constants cover
// common powerful features; other registered features use the same type and
// are validated as lowercase tokens.
type PermissionFeature string

const (
	// PermissionCamera controls access to video input devices.
	PermissionCamera PermissionFeature = "camera"
	// PermissionMicrophone controls access to audio input devices.
	PermissionMicrophone PermissionFeature = "microphone"
	// PermissionGeolocation controls use of the Geolocation API.
	PermissionGeolocation PermissionFeature = "geolocation"
	// PermissionPayment controls use of the Payment Request API.
	PermissionPayment PermissionFeature = "payment"
	// PermissionUSB controls use of the WebUSB API.
	PermissionUSB PermissionFeature = "usb"
	// PermissionFullscreen controls whether elements may request fullscreen.
	PermissionFullscreen PermissionFeature = "fullscreen"
	// PermissionDisplayCapture controls screen capture with getDisplayMedia.
	PermissionDisplayCapture PermissionFeature = "display-capture"
	// PermissionClipboardWrite controls writing to the clipboard through the Clipboard API.
	PermissionClipboardWrite PermissionFeature = "clipboard-write"
	// PermissionBrowsingTopics controls the Topics API used for interest-based advertising.
	PermissionBrowsingTopics PermissionFeature = "browsing-topics"
	// PermissionPublicKeyCreate controls registering a WebAuthn credential, such as a passkey.
	PermissionPublicKeyCreate PermissionFeature = "publickey-credentials-create"
	// PermissionPublicKeyGet controls signing in with a WebAuthn credential, such as a passkey.
	PermissionPublicKeyGet PermissionFeature = "publickey-credentials-get"
)

// PermissionDirective grants one feature to an allowlist. The zero allowlist
// disables the feature everywhere (feature=()). Any grants every origin (*)
// and excludes Self and Origins. Origins are exact HTTP(S) origins.
type PermissionDirective struct {
	// Feature is the controlled feature: a lowercase token of at most 64 bytes, listed once per policy.
	Feature PermissionFeature
	// Self allows the page's own origin to use the feature.
	Self bool
	// Any allows every origin (*). It cannot be combined with Self or Origins.
	Any bool
	// Origins lists up to 32 exact HTTP(S) origins that may use the feature.
	Origins []Origin
}

const maxPermissionDirectives = 64
const maxPermissionOrigins = 32

// compilePermissionsPolicy serializes directives as a Structured Fields
// dictionary, for example: camera=(), geolocation=(self "https://maps.example").
func compilePermissionsPolicy(directives []PermissionDirective) (HeaderValue, error) {
	if len(directives) > maxPermissionDirectives {
		return "", safeerror.NewFault(fault.Invalid, "permissions policy exceeds its directive bound")
	}
	seen := make(map[PermissionFeature]bool, len(directives))
	members := make([]string, 0, len(directives))
	for _, directive := range directives {
		if !validPermissionFeature(directive.Feature) {
			return "", safeerror.NewFault(fault.Invalid, "permissions policy feature must be a lowercase token")
		}
		if seen[directive.Feature] {
			return "", safeerror.NewFault(fault.Duplicate, "permissions policy feature is repeated")
		}
		seen[directive.Feature] = true
		if len(directive.Origins) > maxPermissionOrigins || directive.Any && (directive.Self || len(directive.Origins) != 0) {
			return "", safeerror.NewFault(fault.Invalid, "permissions policy allowlist is invalid or unbounded")
		}
		if directive.Any {
			members = append(members, string(directive.Feature)+"=*")
			continue
		}
		items := make([]string, 0, len(directive.Origins)+1)
		if directive.Self {
			items = append(items, "self")
		}
		origins := make(map[Origin]bool, len(directive.Origins))
		for _, input := range directive.Origins {
			origin, err := ParseOrigin(string(input))
			if err != nil || origin == NullOrigin || origins[origin] {
				return "", safeerror.NewFault(fault.Invalid, "permissions policy origins must be distinct HTTP(S) origins")
			}
			origins[origin] = true
			items = append(items, `"`+string(origin)+`"`)
		}
		members = append(members, string(directive.Feature)+"=("+strings.Join(items, " ")+")")
	}
	return HeaderValue(strings.Join(members, ", ")), nil
}

func validPermissionFeature(feature PermissionFeature) bool {
	if feature == "" || len(feature) > 64 || feature[0] < 'a' || feature[0] > 'z' {
		return false
	}
	for i := range len(feature) {
		c := feature[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}
