package http

import (
	stdhttp "net/http"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// CookieName is case-sensitive and distinct from HTTP header names.
type CookieName string

// Validate checks the cookie name using the HTTP token name rules.
func (n CookieName) Validate() error { return HeaderName(n).Validate() }

// MaxCookieBytes bounds a complete outgoing Set-Cookie field, including scope.
const MaxCookieBytes = 4096

// Request bounds are generous parser-work limits for all cookies a browser may
// send to this host, including those owned by other applications or scripts.
const maxCookieRequestBytes = 64 << 10
const maxCookieRequestFields = 256
const maxCookieRequestPairs = 2048

// CookieOptions owns scope and browser persistence. Zero MaxAge/Expires means a
// session cookie; Clear performs deletion explicitly. MaxAge takes precedence
// over Expires, matching browser semantics. Durations must be whole seconds.
// Native SameSite values are reused, not represented by framework strings.
type CookieOptions struct {
	// Path limits the URL paths that receive the cookie. It is required, starts with "/" and is at most 1024 bytes.
	Path string
	// Domain also sends the cookie to subdomains of the named host; empty keeps it on the host that set it.
	// A leading dot is removed.
	Domain string
	// Secure limits the cookie to HTTPS. SameSite=None, Partitioned and the __Secure- and __Host- name
	// prefixes require it.
	Secure bool
	// HTTPOnly hides the cookie from page JavaScript.
	HTTPOnly bool
	// SameSite controls whether cross-site requests carry the cookie. Zero and SameSiteDefaultMode send no
	// attribute, which leaves the choice to the browser.
	SameSite stdhttp.SameSite
	// Partitioned asks the browser to keep a separate cookie for each top-level site (CHIPS). It requires Secure.
	Partitioned bool
	// MaxAge is how long the browser keeps the cookie; zero omits Max-Age, and a negative or fractional-second
	// value is refused. SignedCookie and EncryptedCookie also enforce it as an expiry inside the value.
	MaxAge time.Duration
	// Expires is the time at which the browser drops the cookie; zero omits it, and MaxAge wins when both are
	// set. The year must be 1601 to 9999. SignedCookie and EncryptedCookie enforce it inside the value only
	// when MaxAge is zero.
	Expires time.Time
}

// DefaultCookieOptions returns host-only, Secure, HttpOnly, SameSite=Lax scope at /.
// Local plain-HTTP applications may explicitly set Secure=false. Do not infer it
// from an unvalidated forwarding header; request-dependent policy uses IsSecure.
func DefaultCookieOptions() CookieOptions {
	return CookieOptions{Path: "/", Secure: true, HTTPOnly: true, SameSite: stdhttp.SameSiteLaxMode}
}

func compileCookieOptions(name CookieName, o CookieOptions) (CookieOptions, error) {
	if err := name.Validate(); err != nil {
		return CookieOptions{}, err
	}
	if o.Path == "" || !strings.HasPrefix(o.Path, "/") || len(o.Path) > 1024 || len(o.Domain) > 253 {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cookie requires a bounded absolute path and domain")
	}
	if o.MaxAge < 0 || o.MaxAge%time.Second != 0 || int64(int(o.MaxAge/time.Second)) != int64(o.MaxAge/time.Second) {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cookie MaxAge requires nonnegative whole seconds")
	}
	if o.SameSite != 0 && o.SameSite != stdhttp.SameSiteDefaultMode && o.SameSite != stdhttp.SameSiteLaxMode && o.SameSite != stdhttp.SameSiteStrictMode && o.SameSite != stdhttp.SameSiteNoneMode {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "invalid cookie SameSite policy")
	}
	if (o.SameSite == stdhttp.SameSiteNoneMode || o.Partitioned) && !o.Secure {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cross-site or partitioned cookies require Secure")
	}
	if o.Domain == "." {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cookie domain cannot be a lone dot")
	}
	o.Domain = strings.ToLower(strings.TrimPrefix(o.Domain, "."))
	if !o.Expires.IsZero() {
		o.Expires = o.Expires.UTC()
		if o.Expires.Year() > 9999 {
			return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cookie expiry exceeds the HTTP date range")
		}
	}
	native := nativeCookie(name, o, "")
	if err := native.Valid(); err != nil {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "invalid cookie scope or lifetime")
	}
	if strings.HasPrefix(string(name), "__Secure-") && !o.Secure {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "__Secure- cookie requires Secure")
	}
	if strings.HasPrefix(string(name), "__Host-") && (!o.Secure || o.Domain != "" || o.Path != "/") {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "__Host- cookie requires Secure, host-only scope and Path=/")
	}
	if len(native.String()) > MaxCookieBytes {
		return CookieOptions{}, safeerror.NewFault(fault.Invalid, "cookie scope exceeds its header bound")
	}
	return o, nil
}
func nativeCookie(name CookieName, o CookieOptions, text string) *stdhttp.Cookie {
	return &stdhttp.Cookie{Name: string(name), Value: text, Path: o.Path, Domain: o.Domain, Secure: o.Secure, HttpOnly: o.HTTPOnly, SameSite: o.SameSite, Partitioned: o.Partitioned, MaxAge: int(o.MaxAge / time.Second), Expires: o.Expires}
}

// cookieScope binds signatures to every scope/security attribute, not just name.
// NUL cannot occur in any validated attribute, and TTL is signed in the envelope.
func cookieScope(name CookieName, o CookieOptions) string {
	return string(name) + "\x00" + o.Domain + "\x00" + o.Path + "\x00" + strconv.FormatBool(o.Secure) + "\x00" + strconv.FormatBool(o.HTTPOnly) + "\x00" + strconv.Itoa(int(o.SameSite)) + "\x00" + strconv.FormatBool(o.Partitioned)
}
