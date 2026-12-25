// Package postgres adapts pgx to Foundry's database contracts. Configuration is
// explicit and construction performs no connection or schema migration.
package postgres

import (
	"context"
	"crypto/tls"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// TLSMode selects a single transport policy without plaintext fallback.
type TLSMode string

const (
	// VerifyFull encrypts the connection and verifies the server certificate and host name; DefaultConfig uses it, and a TLSConfig that skips verification is refused with it.
	VerifyFull TLSMode = "verify-full"
	// RequireTLS encrypts the connection but does not verify the server certificate or host name, even when
	// TLSConfig supplies roots.
	RequireTLS TLSMode = "require"
	// DisableTLS connects in plaintext; a TLSConfig is refused with it.
	DisableTLS TLSMode = "disable"
)

// Config owns explicit endpoint, credential and resource settings. TLSConfig is
// an optional standard TLS configuration; certificate/key material must remain
// immutable after handing it to the adapter, as required by crypto/tls.
type Config struct {
	// RegisterTypes configures each physical connection before it enters the pool.
	// Use the scoped registry for custom PostgreSQL codecs and Go type mappings.
	// The registry cannot be retained or used after this callback returns.
	RegisterTypes func(context.Context, *TypeRegistry) error
	// Host is the server's TCP host name or IP address, required; spaces, commas and slashes are refused, so no Unix
	// socket or host list. It is also the TLS server name unless TLSConfig.ServerName is set.
	Host string
	// Port is the server's TCP port; zero is refused and DefaultConfig sets 5432.
	Port uint16
	// Database is the name of the database to connect to; it is required.
	Database string
	// User is the PostgreSQL role to log in as; it is required and is not taken from PGUSER.
	User string
	// Password authenticates User; empty is accepted. It is not read from PGPASSWORD or a password file.
	Password secret.String
	// TLS selects the transport policy; DefaultConfig sets VerifyFull and an empty value is refused.
	TLS TLSMode
	// TLSConfig optionally supplies roots, a server name or client certificates. It is refused with DisableTLS, and
	// version limits below TLS 1.2 are refused.
	TLSConfig *tls.Config
	// ApplicationName is sent as application_name, which pg_stat_activity shows; DefaultConfig sets foundry-go.
	ApplicationName string
	// Schema selects one existing application schema with no public fallback.
	// Empty preserves the server default. Scoped pools restore this on checkout.
	Schema string
	// Pool sets the connection limits and the connect, acquire, commit and startup deadlines. Its zero value is
	// refused; DefaultConfig uses database.DefaultPoolConfig.
	Pool database.PoolConfig
	// StatementCacheCapacity is the number of prepared statements cached per connection, at most 65536;
	// DefaultConfig sets 512. Zero disables the cache: a query is then described and executed in two round trips,
	// which a transaction-pooling proxy can send to different server connections, so zero does not make such a
	// proxy safe.
	StatementCacheCapacity int
	// MaxProtocolMessageBytes caps one message body from the server, not a whole result; a larger one fails the
	// query. Allowed: 1024 bytes to 1 GiB (zero is refused); DefaultConfig sets 64 MiB.
	MaxProtocolMessageBytes int
	// StatementTimeout is the server's statement_timeout, set per connection; a statement past it fails with
	// database.QueryCanceled. Zero keeps the server default; otherwise use whole milliseconds.
	StatementTimeout time.Duration
	// LockTimeout is the server's lock_timeout, set per connection; a lock wait past it fails with
	// database.LockNotAvailable. Zero keeps the server default; otherwise use whole milliseconds.
	LockTimeout time.Duration
	// IdleInTransactionSessionTimeout is the server's idle_in_transaction_session_timeout: PostgreSQL ends a
	// session left idle inside a transaction. Zero keeps the server default; otherwise use whole milliseconds.
	IdleInTransactionSessionTimeout time.Duration
}

// maxSessionTimeout is PostgreSQL's integer millisecond GUC upper bound.
const maxSessionTimeout = time.Duration(1<<31-1) * time.Millisecond

// DefaultConfig requires an explicit endpoint and user. It verifies TLS peers,
// sets UTC session time, and bounds both statement caching and protocol messages.
func DefaultConfig() Config {
	return Config{Port: 5432, TLS: VerifyFull, ApplicationName: "foundry-go", Pool: database.DefaultPoolConfig(), StatementCacheCapacity: 512, MaxProtocolMessageBytes: 64 << 20}
}

func validText(value string) bool { return utf8.ValidString(value) && !strings.ContainsRune(value, 0) }

// Validate checks endpoint text, schema, TLS policy, protocol bounds, timeouts and pool settings.
// Invalid settings return fault.Invalid before connecting.
func (c Config) Validate() error {
	if c.Schema != "" && (!sqlname.Valid(c.Schema) || strings.HasPrefix(strings.ToLower(c.Schema), "pg_") || strings.EqualFold(c.Schema, "information_schema")) {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL scope requires a non-system schema identifier")
	}
	var empty []string
	for _, field := range [...]struct {
		name  string
		empty bool
	}{{"host", c.Host == ""}, {"port", c.Port == 0}, {"database", c.Database == ""}, {"user", c.User == ""}} {
		if field.empty {
			empty = append(empty, field.name)
		}
	}
	if len(empty) > 0 {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL needs a value for "+strings.Join(empty, ", "))
	}
	if strings.TrimSpace(c.Host) != c.Host || strings.ContainsAny(c.Host, ",/\\ \t\r\n") || !validText(c.Host) || !validText(c.Database) || !validText(c.User) || !validText(c.Password.Reveal()) || !validText(c.ApplicationName) {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL host must be one name or address, and host, database, user, password and application name must be valid text")
	}
	if c.StatementCacheCapacity < 0 || c.StatementCacheCapacity > 65536 || c.MaxProtocolMessageBytes < 1024 || c.MaxProtocolMessageBytes > 1<<30 {
		return safeerror.NewFault(fault.Invalid, "invalid PostgreSQL statement cache or protocol message bound")
	}
	for _, limit := range []time.Duration{c.StatementTimeout, c.LockTimeout, c.IdleInTransactionSessionTimeout} {
		if limit < 0 || limit%time.Millisecond != 0 || limit > maxSessionTimeout {
			return safeerror.NewFault(fault.Invalid, "PostgreSQL session timeouts must be whole non-negative milliseconds within the server bound")
		}
	}
	switch c.TLS {
	case VerifyFull, RequireTLS:
		if c.TLSConfig != nil {
			if c.TLSConfig.MinVersion != 0 && c.TLSConfig.MinVersion < tls.VersionTLS12 {
				return safeerror.NewFault(fault.Invalid, "PostgreSQL TLS requires TLS 1.2 or newer")
			}
			minimum := max(c.TLSConfig.MinVersion, tls.VersionTLS12)
			if c.TLSConfig.MaxVersion != 0 && c.TLSConfig.MaxVersion < minimum {
				return safeerror.NewFault(fault.Invalid, "PostgreSQL TLS version bounds conflict")
			}
			if c.TLS == VerifyFull && c.TLSConfig.InsecureSkipVerify {
				return safeerror.NewFault(fault.Invalid, "verify-full cannot disable TLS peer verification")
			}
		}
	case DisableTLS:
		if c.TLSConfig != nil {
			return safeerror.NewFault(fault.Invalid, "disabled PostgreSQL TLS cannot also configure TLS")
		}
	default:
		return safeerror.NewFault(fault.Invalid, "PostgreSQL tls must be verify-full, require or disable")
	}
	return c.Pool.Validate()
}

// ParseURL decodes an explicit postgres/postgresql URL without libpq environment
// fallback or credential-file access. It accepts only sslmode and application_name
// query keys. Other settings use typed Config fields. Unknown/repeated keys fail.
func ParseURL(value secret.String) (Config, error) {
	parsed, err := url.Parse(value.Reveal())
	if err != nil {
		return Config{}, safeerror.WrapFault(fault.Invalid, "invalid PostgreSQL URL", err)
	}
	if (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Opaque != "" || parsed.Fragment != "" || parsed.ForceQuery || parsed.User == nil || parsed.Hostname() == "" || !strings.HasPrefix(parsed.Path, "/") {
		return Config{}, safeerror.NewFault(fault.Invalid, "PostgreSQL URL needs an explicit host, user and database")
	}
	config := DefaultConfig()
	if strings.HasSuffix(parsed.Host, ":") {
		return Config{}, safeerror.NewFault(fault.Invalid, "PostgreSQL URL has an empty explicit port")
	}
	config.Host = parsed.Hostname()
	config.Database = strings.TrimPrefix(parsed.Path, "/")
	config.User = parsed.User.Username()
	password, _ := parsed.User.Password()
	config.Password = secret.New(password)
	if port := parsed.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return Config{}, safeerror.NewFault(fault.Invalid, "invalid PostgreSQL URL port")
		}
		config.Port = uint16(number)
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return Config{}, safeerror.WrapFault(fault.Invalid, "invalid PostgreSQL URL query", err)
	}
	for key, values := range query {
		if len(values) != 1 {
			return Config{}, safeerror.NewFault(fault.Invalid, "PostgreSQL URL repeats a query setting")
		}
		switch key {
		case "sslmode":
			config.TLS = TLSMode(values[0])
		case "application_name":
			config.ApplicationName = values[0]
		default:
			return Config{}, safeerror.NewFault(fault.Invalid, "unsupported PostgreSQL URL query setting; use typed configuration")
		}
	}
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c Config) snapshot() Config {
	if c.TLSConfig != nil {
		c.TLSConfig = c.TLSConfig.Clone()
		if c.TLSConfig.RootCAs != nil {
			c.TLSConfig.RootCAs = c.TLSConfig.RootCAs.Clone()
		}
		if c.TLSConfig.ClientCAs != nil {
			c.TLSConfig.ClientCAs = c.TLSConfig.ClientCAs.Clone()
		}
	}
	return c
}
