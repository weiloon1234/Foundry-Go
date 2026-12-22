package application

import (
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/mfa"
	mfapg "github.com/weiloon1234/Foundry-Go/auth/mfa/postgres"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	sessionpg "github.com/weiloon1234/Foundry-Go/auth/session/postgres"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	tokenpg "github.com/weiloon1234/Foundry-Go/auth/token/postgres"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// SessionSettings configures the session store and its database schema.
type SessionSettings struct {
	// Enabled registers the session store and its migrations; NewBrowserGuard needs it.
	Enabled bool
	// Database is the connection that holds the session table; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema of the session table (default public); an empty or invalid name is
	// refused.
	Schema string
	// Config sets lifetimes, per-subject limits and operation bounds. A zero Namespace becomes the
	// application's, with ".auth.sessions" added.
	Config session.Config
}

// TokenSettings configures the token store and its database schema.
type TokenSettings struct {
	// Enabled registers the token store and its migrations; NewTokenGuard needs it.
	Enabled bool
	// Database is the connection that holds the token tables; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema of the token tables (default public); an empty or invalid name is
	// refused.
	Schema string
	// Config sets lifetimes, per-subject limits and operation bounds. A zero Namespace becomes the
	// application's, with ".auth.tokens" added.
	Config token.Config
}

// MFASettings configures the application MFA store. It requires application
// encryption keys; factor secrets are encrypted with the application key ring.
// Schema holds the factor table and must also resolve the domain models that
// factor callbacks lock. Config.Issuer defaults to the application name.
type MFASettings struct {
	// Enabled registers the store behind Services.MFA and its migrations; off by default.
	Enabled bool
	// Database is the connection that holds the factor table; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema on that connection (default public); an empty or invalid name is
	// refused.
	Schema string
	// Config sets the issuer, TOTP window, recovery codes and operation bounds. A zero Namespace becomes the
	// application's, with ".auth.mfa" added.
	Config mfa.Config
}

// BrowserGuardSettings configures a browser guard's session cookie and CSRF protection.
//
//foundry:config
type BrowserGuardSettings struct {
	// Cookie names the session cookie (default __Host-foundry_<guard>, which needs Secure, no Domain and Path
	// "/"). Two guards must not share name, domain and path.
	Cookie http.CookieName
	// Options are the cookie attributes. HTTPOnly must stay true, and MaxAge and Expires must be zero because
	// the issued session sets them.
	Options http.CookieOptions
	// CSRF lists the origins, besides the request's own, that may send unsafe requests to this guard's
	// session routes.
	CSRF http.CSRFConfig
}

// DefaultBrowserGuardSettings returns browser session defaults with a host cookie named for the
// guard.
func DefaultBrowserGuardSettings(name auth.GuardName) BrowserGuardSettings {
	c := http.DefaultBrowserSessionConfig()
	c.Cookie = http.CookieName("__Host-foundry_" + string(name))
	return BrowserGuardSettings{Cookie: c.Cookie, Options: c.Options, CSRF: c.CSRF}
}
func (s BrowserGuardSettings) runtime(source clock.Clock) http.BrowserSessionConfig {
	return http.BrowserSessionConfig{Cookie: s.Cookie, Options: s.Options, CSRF: s.CSRF, Clock: source}
}

// BrowserGuards maps guard names to browser session settings.
type BrowserGuards map[auth.GuardName]BrowserGuardSettings

// UnmarshalText decodes the guard table and replaces the receiver only on success.
func (m *BrowserGuards) UnmarshalText(data []byte) error {
	schema, err := BrowserGuardSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, DefaultBrowserGuardSettings, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// BrowserSettings configures named browser guards and their default.
type BrowserSettings struct {
	// Default is the guard NewBrowserGuard uses for an empty name (default "web"); it must be a key of Guards
	// when sessions are enabled.
	Default auth.GuardName
	// Guards holds one cookie and CSRF policy per guard name, 1 to 128 entries. A guard decoded from
	// configuration starts from DefaultBrowserGuardSettings of its name.
	Guards BrowserGuards
}

// AuthSettings configures authentication registries, stores, and default guards.
type AuthSettings struct {
	// Registry bounds the concurrency and time of the guard and policy callbacks of the AuthorizationKey
	// registry; every build validates it.
	Registry auth.Config
	// Sessions configures the cookie session store; off by default.
	Sessions SessionSettings
	// Tokens configures the bearer token store; off by default.
	Tokens TokenSettings
	// MFA configures multi-factor authentication; off by default.
	MFA MFASettings
	// Browser names the browser guards and their cookie policies; it is checked only when sessions are
	// enabled.
	Browser BrowserSettings
	// DefaultTokenGuard is the guard name NewTokenGuard uses for an empty name (default "api").
	DefaultTokenGuard auth.GuardName
}

// DefaultAuthSettings returns the default authentication configuration.
func DefaultAuthSettings() AuthSettings {
	return AuthSettings{Registry: auth.DefaultConfig(), Sessions: SessionSettings{Schema: sessionpg.DefaultConfig().Schema, Config: session.DefaultConfig(keyspace.Namespace{})}, Tokens: TokenSettings{Schema: tokenpg.DefaultConfig().Schema, Config: token.DefaultConfig(keyspace.Namespace{})}, MFA: MFASettings{Schema: mfapg.DefaultConfig().Schema, Config: mfa.DefaultConfig(keyspace.Namespace{}, "")}, Browser: BrowserSettings{Default: "web", Guards: BrowserGuards{"web": DefaultBrowserGuardSettings("web")}}, DefaultTokenGuard: "api"}
}

// prepareMFA fills MFA defaults from the application and validates that its
// factor secrets can be encrypted, before any resource is acquired.
func prepareMFA(c *MFASettings, s Settings, source clock.Clock) error {
	if !c.Enabled {
		return nil
	}
	if !s.Encryption.Enabled() {
		return safeerror.NewFault(fault.Missing, "MFA requires application encryption keys (Encryption.KeyID and Encryption.Key)")
	}
	if c.Config.Namespace == (keyspace.Namespace{}) {
		c.Config.Namespace = s.Services.Namespace
		c.Config.Namespace.Application += ".auth.mfa"
	}
	if c.Config.Issuer == "" {
		c.Config.Issuer = s.Services.Namespace.Application
	}
	for _, err := range []error{c.Config.Validate(), (mfapg.Config{Schema: c.Schema, Clock: source}).Validate()} {
		if err != nil {
			return err
		}
	}
	return nil
}
