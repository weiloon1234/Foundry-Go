// Package redis owns an explicitly configured Redis connection pool. Feature
// packages consume its focused capabilities; application code uses typed handles.
package redis

import (
	"crypto/tls"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	driver "github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// TLSMode selects verified TLS or explicitly unencrypted transport. There is no
// automatic downgrade or fallback to a different endpoint.
type TLSMode string

const (
	// VerifyTLS encrypts the connection with TLS 1.2 or newer and verifies the server certificate and host name; DefaultConfig uses it, and a TLSConfig that skips verification is refused with it.
	VerifyTLS TLSMode = "verify-full"
	// DisableTLS sends commands and credentials unencrypted; Config.TLSConfig must be nil with it.
	DisableTLS TLSMode = "disable"
)

// Config addresses one standalone Redis server. It performs no environment or
// credential-file discovery. Cluster and Sentinel routing are not implemented.
// TLS certificate/key material must remain immutable after Prepare.
type Config struct {
	// Host is the server host name or IP address, without a port or IPv6 brackets. It is required.
	Host string
	// Port is the server TCP port. Zero is refused; DefaultConfig sets 6379.
	Port uint16
	// Database is the logical database number selected on each connection. Negative values are refused.
	// It does not separate pub/sub channels.
	Database int
	// User is the Redis ACL user name, sent only with a non-empty Password. A name other than "default"
	// without a Password is refused. An empty User with a Password authenticates the default user.
	User string
	// Password authenticates each connection. Empty sends no credentials.
	Password secret.String
	// TLS must be VerifyTLS, which DefaultConfig sets, or DisableTLS; an empty value is refused.
	TLS TLSMode
	// TLSConfig customizes VerifyTLS, for example with private roots or a client certificate; nil is
	// allowed. An empty ServerName becomes Host. InsecureSkipVerify and versions below TLS 1.2 are refused.
	TLSConfig *tls.Config
	// MaxConnections caps the pooled command connections, 1 to 65536 (DefaultConfig: 64). The shared
	// pub/sub connection is extra.
	MaxConnections int
	// MaxOperations caps the commands admitted at once, including those waiting for a pooled connection,
	// from MaxConnections to 1048576 (DefaultConfig: 1024). A command over the cap waits at most
	// OperationTimeout, and never more than five seconds, then fails with fault.Overloaded.
	MaxOperations int
	// MaxSubscriptions bounds live pub/sub subscriptions, which share one connection.
	MaxSubscriptions int
	// ConnectTimeout bounds each connectivity check of Start and each dial, including the TLS handshake.
	// It must be positive (DefaultConfig: 5s).
	ConnectTimeout time.Duration
	// StartupTimeout is how long Start repeats its connectivity check while Redis is not reachable, closes
	// the connection or still loads its data. Refused credentials, a refused certificate and a missing
	// permission fail at once. Zero makes one attempt; a negative value is refused (DefaultConfig: 15s).
	StartupTimeout time.Duration
	// OperationTimeout bounds each admitted command and each socket read or write of a command; it is
	// also the pub/sub heartbeat interval. It must be positive (DefaultConfig: 5s).
	OperationTimeout time.Duration
	// PoolTimeout bounds the wait for a free pooled connection; a wait that it ends fails with
	// fault.Overloaded and the command does not run. The wait also counts against OperationTimeout, which
	// ends it first unless PoolTimeout is shorter; the error is then context.DeadlineExceeded. It must be
	// positive (DefaultConfig: 5s).
	PoolTimeout time.Duration
	// MaxIdleTime is how long a pooled connection may sit idle before it is replaced instead of reused.
	// It must be positive (DefaultConfig: 5 minutes).
	MaxIdleTime time.Duration
	// MaxLifetime is the age at which a pooled connection is replaced instead of reused. It must be
	// positive (DefaultConfig: 30 minutes).
	MaxLifetime time.Duration
	// MaxValueBytes bounds cache writes and server-side reads before GET returns
	// the value. It also caps publication payloads and redis/data values, and must be
	// from 1 byte to 512 MiB (DefaultConfig: 1 MiB). It is not a bound on an
	// untrusted server's RESP parser allocations.
	MaxValueBytes int
}

// DefaultConfig sizes the pool like go-redis's own default (10 connections per
// CPU) on a typical 4–8 core host, with a fixed value so configuration
// validation stays deterministic across machines. MaxOperations bounds admitted
// commands, including those waiting for a pooled connection; a burst beyond it
// queues briefly and then reports fault.Overloaded.
func DefaultConfig() Config {
	return Config{Port: 6379, TLS: VerifyTLS, MaxConnections: 64, MaxOperations: 1024, MaxSubscriptions: 64,
		ConnectTimeout: 5 * time.Second, StartupTimeout: 15 * time.Second, OperationTimeout: 5 * time.Second, PoolTimeout: 5 * time.Second,
		MaxIdleTime: 5 * time.Minute, MaxLifetime: 30 * time.Minute, MaxValueBytes: 1 << 20}
}

// Validate checks the explicit endpoint, credentials, capacity, timeouts, and TLS policy without connecting.
func (c Config) Validate() error {
	if c.Host == "" {
		return safeerror.NewFault(fault.Invalid, "Redis needs a value for host")
	}
	if strings.ContainsAny(c.Host, ",/\\ \t\r\n") || !validText(c.Host) || c.Port == 0 || c.Database < 0 || c.Database > int(^uint32(0)>>1) || !validText(c.User) || !validText(c.Password.Reveal()) {
		return safeerror.NewFault(fault.Invalid, "Redis needs an explicit TCP endpoint and valid credentials/database")
	}
	if strings.Contains(c.Host, ":") {
		if _, err := netip.ParseAddr(c.Host); err != nil {
			return safeerror.NewFault(fault.Invalid, "Redis host must be a name or an address, without brackets or a port")
		}
	}
	// The driver authenticates only with a password, so the name would be ignored.
	if c.User != "" && c.User != "default" && c.Password.Reveal() == "" {
		return safeerror.NewFault(fault.Invalid, "a Redis user requires a password")
	}
	if c.MaxConnections <= 0 || c.MaxConnections > 65536 || c.MaxOperations < c.MaxConnections || c.MaxOperations > 1<<20 || c.MaxSubscriptions <= 0 || c.MaxSubscriptions > 65536 || c.ConnectTimeout <= 0 || c.StartupTimeout < 0 || c.OperationTimeout <= 0 || c.PoolTimeout <= 0 || c.MaxIdleTime <= 0 || c.MaxLifetime <= 0 || c.MaxValueBytes <= 0 || c.MaxValueBytes > 512<<20 {
		return safeerror.NewFault(fault.Invalid, "invalid Redis connection, operation or payload bounds")
	}
	switch c.TLS {
	case VerifyTLS:
		if c.TLSConfig != nil {
			v := c.TLSConfig
			if v.InsecureSkipVerify || v.MinVersion != 0 && v.MinVersion < tls.VersionTLS12 || v.MaxVersion != 0 && v.MaxVersion < max(v.MinVersion, tls.VersionTLS12) {
				return safeerror.NewFault(fault.Invalid, "Redis TLS requires verified peers and TLS 1.2 or newer")
			}
		}
	case DisableTLS:
		if c.TLSConfig != nil {
			return safeerror.NewFault(fault.Invalid, "disabled Redis TLS cannot configure TLS")
		}
	default:
		return safeerror.NewFault(fault.Invalid, "Redis tls must be verify-full or disable")
	}
	return nil
}

func validText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }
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
func driverOptions(c Config) *driver.Options {
	var transport *tls.Config
	if c.TLS == VerifyTLS {
		transport = &tls.Config{MinVersion: tls.VersionTLS12}
		if c.TLSConfig != nil {
			transport = c.TLSConfig.Clone()
			transport.MinVersion = max(transport.MinVersion, tls.VersionTLS12)
		}
		if transport.ServerName == "" {
			transport.ServerName = c.Host
		}
	}
	options := &driver.Options{Network: "tcp", Addr: net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))),
		Username: c.User, Password: c.Password.Reveal(), DB: c.Database, TLSConfig: transport,
		Protocol: 2, MaxRetries: -1, DialerRetries: 1, ContextTimeoutEnabled: true,
		DialTimeout: c.ConnectTimeout, ReadTimeout: c.OperationTimeout, WriteTimeout: c.OperationTimeout,
		PoolTimeout: c.PoolTimeout, PoolSize: c.MaxConnections, MaxActiveConns: c.MaxConnections,
		MaxIdleConns: c.MaxConnections, MaxConcurrentDials: c.MaxConnections,
		ConnMaxIdleTime: c.MaxIdleTime, ConnMaxLifetime: c.MaxLifetime,
		// The driver's separate pipeline pool is not bounded by MaxActiveConns.
		PipelinePoolSize: -1,
		DisableIdentity:  true, MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled}}
	if transport != nil {
		options.Dialer = tlsDialer(transport, c.ConnectTimeout)
	}
	return options
}
