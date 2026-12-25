package infrastructure

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

// PostgreSQLSettings is the serializable subset of postgres.Config. The explicit
// adapter API remains available for custom certificates/native customization.
type PostgreSQLSettings struct {
	// Host is the TCP host name or IP address of the server, required; Unix sockets and host lists are refused.
	Host string
	// Port is the server TCP port; zero is refused and the default is 5432.
	Port uint16
	// Database is the name of the database to connect to, required.
	Database string
	// User is the PostgreSQL role to log in as, required; PGUSER is not read.
	User string
	// Schema selects one existing application schema without a public fallback; system schemas are refused. Empty
	// keeps the server default.
	Schema string
	// Password authenticates User; empty is accepted. PGPASSWORD and password files are not read.
	Password secret.String
	// TLS is verify-full (the default), require (no certificate check) or disable; an empty value is refused.
	TLS postgres.TLSMode
	// ApplicationName is sent as application_name, which pg_stat_activity shows (default foundry-go).
	ApplicationName string
	// Pool sets the connection limits and the connect, acquire, commit and startup deadlines of this endpoint; a
	// zero value is refused.
	Pool database.PoolConfig
	// StatementCacheCapacity is the number of prepared statements cached per connection, from 0 (no cache) to
	// 65536 (default 512).
	StatementCacheCapacity int
	// MaxProtocolMessageBytes caps one message from the server, from 1024 bytes to 1 GiB (default 64 MiB); a
	// larger one fails the query.
	MaxProtocolMessageBytes int
	// StatementTimeout is the server statement_timeout in whole milliseconds; zero keeps the server default.
	StatementTimeout time.Duration
	// LockTimeout is the server lock_timeout in whole milliseconds; zero keeps the server default.
	LockTimeout time.Duration
	// IdleInTransactionSessionTimeout makes the server end a session left idle in a transaction for this long, in
	// whole milliseconds; zero keeps the server default.
	IdleInTransactionSessionTimeout time.Duration
}

// PostgreSQLSettingsFromConfig converts PostgreSQL driver configuration to infrastructure
// settings.
func PostgreSQLSettingsFromConfig(c postgres.Config) PostgreSQLSettings {
	return PostgreSQLSettings{Host: c.Host, Port: c.Port, Database: c.Database, User: c.User, Password: c.Password, TLS: c.TLS, ApplicationName: c.ApplicationName, Schema: c.Schema, Pool: c.Pool, StatementCacheCapacity: c.StatementCacheCapacity, MaxProtocolMessageBytes: c.MaxProtocolMessageBytes, StatementTimeout: c.StatementTimeout, LockTimeout: c.LockTimeout, IdleInTransactionSessionTimeout: c.IdleInTransactionSessionTimeout}
}

// Config converts infrastructure settings to PostgreSQL driver configuration.
func (s PostgreSQLSettings) Config() postgres.Config {
	return postgres.Config{Host: s.Host, Port: s.Port, Database: s.Database, User: s.User, Password: s.Password, TLS: s.TLS, ApplicationName: s.ApplicationName, Schema: s.Schema, Pool: s.Pool, StatementCacheCapacity: s.StatementCacheCapacity, MaxProtocolMessageBytes: s.MaxProtocolMessageBytes, StatementTimeout: s.StatementTimeout, LockTimeout: s.LockTimeout, IdleInTransactionSessionTimeout: s.IdleInTransactionSessionTimeout}
}

// ConnectionSettings defines one logical primary/read topology.
//
//foundry:config
type ConnectionSettings struct {
	// Primary is the endpoint of writes and transactions, and of reads when no read endpoint applies.
	Primary PostgreSQLSettings
	// ReadEnabled adds the Read endpoint as a read pool.
	ReadEnabled bool
	// Read is the read endpoint, used only with ReadEnabled. It is configured in full and takes nothing from
	// Primary; an unreachable one fails startup.
	Read PostgreSQLSettings
	// MaxConnections caps the sum of the Primary and Read Pool.MaxOpen values (default 32). The whole value counts
	// against DatabaseSettings.MaxConnections, also without a read endpoint.
	MaxConnections int
	// SlowQueryThreshold logs statements at least this slow through the
	// application logger, without SQL text or arguments; zero takes
	// DatabaseSettings.SlowQueryThreshold.
	SlowQueryThreshold time.Duration
	// StickyReadWindow routes reads to the primary for this long after a write
	// in a database.StickyReads request scope; zero disables it.
	StickyReadWindow time.Duration
}

// DefaultConnectionSettings returns PostgreSQL routing defaults with matching primary and read
// settings.
func DefaultConnectionSettings() ConnectionSettings {
	c := postgres.DefaultConfig()
	s := PostgreSQLSettingsFromConfig(c)
	return ConnectionSettings{Primary: s, Read: s, MaxConnections: c.Pool.MaxOpen * 2}
}

// Config builds routing configuration, including the read pool only when enabled.
func (s ConnectionSettings) Config() postgres.RoutingConfig {
	c := postgres.RoutingConfig{Primary: s.Primary.Config(), MaxConnections: s.MaxConnections, SlowQueryThreshold: s.SlowQueryThreshold, StickyReadWindow: s.StickyReadWindow}
	if s.ReadEnabled {
		c.Read = value.Set(s.Read.Config())
	}
	return c
}

// Validate validates the derived PostgreSQL routing configuration.
func (s ConnectionSettings) Validate() error { return s.Config().Validate() }

// DatabaseConnections uses generated element keys, including nested durations
// and secrets. Each input entry starts with DefaultConnectionSettings.
type DatabaseConnections map[database.ConnectionName]ConnectionSettings

// UnmarshalText decodes database connection settings, replacing the receiver only on success.
func (m *DatabaseConnections) UnmarshalText(data []byte) error {
	schema, err := ConnectionSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(database.ConnectionName) ConnectionSettings { return DefaultConnectionSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// DatabaseSettings configures named database connections, their default, and the total connection
// budget.
type DatabaseSettings struct {
	// Default names the connection that Services.Database returns and that an empty database reference selects; it
	// must be a key of a non-empty Connections.
	Default database.ConnectionName
	// MaxConnections is the budget for the MaxConnections of all connections together, from 1 to 65536 (default
	// 128); assembly refuses to exceed it.
	MaxConnections int
	// SlowQueryThreshold is the ConnectionSettings.SlowQueryThreshold of every connection that sets none; zero,
	// the default, logs no slow statement of those connections.
	SlowQueryThreshold time.Duration
	// Connections holds the named PostgreSQL connections; an empty map disables the database and leaves
	// Services.Databases nil.
	Connections DatabaseConnections `config:",secret"`
}

// DefaultDatabaseSettings returns database settings with the default name and a 128-connection
// budget.
func DefaultDatabaseSettings() DatabaseSettings {
	return DatabaseSettings{Default: "default", MaxConnections: 128}
}

// routing builds the routing configuration of one named connection.
func (s DatabaseSettings) routing(name database.ConnectionName) postgres.RoutingConfig {
	c := s.Connections[name].Config()
	if c.SlowQueryThreshold == 0 {
		c.SlowQueryThreshold = s.SlowQueryThreshold
	}
	return c
}
