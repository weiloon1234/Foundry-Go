package http

import (
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// CredentialKind identifies how an HTTP request supplies an authentication credential.
type CredentialKind string

const authorizationHeader = "Authorization"
const wwwAuthenticateHeader = "WWW-Authenticate"

const (
	// BearerCredentialKind is a token sent in the Authorization header with the Bearer scheme.
	BearerCredentialKind CredentialKind = "bearer"
	// CookieCredentialKind is a secret read from a named cookie, such as a browser session.
	CookieCredentialKind CredentialKind = "cookie"
	// TicketCredentialKind identifies a server-issued, single-use query credential.
	TicketCredentialKind CredentialKind = "ticket"
)

// CredentialInfo describes where the selected guard reads a credential. It
// contains only public transport names, never tokens or cookie values. Browser
// session cookies also expose their required native origin/CSRF protection.
type CredentialInfo struct {
	// Source is the name of the credential source that the guard reads.
	Source auth.CredentialName `json:"source"`
	// Kind says whether the credential arrives as a bearer header, a cookie or a single-use query ticket.
	Kind CredentialKind `json:"kind"`
	// Name is the transport name: "Authorization", the cookie name or the ticket query parameter.
	Name string `json:"name"`
	// OriginProtection is true when the framework applies origin checks to this cookie. It is false for
	// bearer and ticket credentials and for a cookie source that opted out.
	OriginProtection bool `json:"origin_protection,omitempty"`
}

// Validate checks the credential source and supported credential transport
// metadata.
func (info CredentialInfo) Validate() error {
	if !identifier.Semantic(string(info.Source)) {
		return safeerror.NewFault(fault.Invalid, "credential metadata requires a source")
	}
	switch info.Kind {
	case BearerCredentialKind:
		if info.Name == authorizationHeader && !info.OriginProtection {
			return nil
		}
	case TicketCredentialKind:
		if info.Name == ticketParameter && !info.OriginProtection {
			return nil
		}
	case CookieCredentialKind:
		return CookieName(info.Name).Validate()
	}
	return safeerror.NewFault(fault.Invalid, "unsupported credential transport metadata")
}
