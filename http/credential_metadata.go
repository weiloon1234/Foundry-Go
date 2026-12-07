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
	BearerCredentialKind CredentialKind = "bearer"
	CookieCredentialKind CredentialKind = "cookie"
	// TicketCredentialKind identifies a server-issued, single-use query credential.
	TicketCredentialKind CredentialKind = "ticket"
)

// CredentialInfo describes where the selected guard reads a credential. It
// contains only public transport names, never tokens or cookie values. Browser
// session cookies also expose their required native origin/CSRF protection.
type CredentialInfo struct {
	Source           auth.CredentialName `json:"source"`
	Kind             CredentialKind      `json:"kind"`
	Name             string              `json:"name"`
	OriginProtection bool                `json:"origin_protection,omitempty"`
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
