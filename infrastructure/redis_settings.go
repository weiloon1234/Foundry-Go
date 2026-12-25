package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/redis"
	"github.com/weiloon1234/Foundry-Go/secret"
	"time"
)

// RedisConnectionSettings addresses one standalone server, with verified TLS by
// default. Custom TLS certificates use the advanced redis.Config/module API.
//
//foundry:config
type RedisConnectionSettings struct {
	// Host is the server host name or IP address without a port or IPv6 brackets, required.
	Host string
	// Port is the server TCP port; zero is refused and the default is 6379.
	Port uint16
	// Database is the logical database number; negative values are refused. It does not separate pub/sub channels.
	Database int
	// User is the ACL user name, sent only together with a non-empty Password; a user other than "default"
	// without one is refused.
	User string
	// Password authenticates each connection; empty sends no credentials.
	Password secret.String
	// TLS is verify-full (the default) or disable; an empty value is refused.
	TLS redis.TLSMode
	// MaxConnections caps the pooled command connections, from 1 to 65536 (default 64).
	MaxConnections int
	// MaxOperations caps the commands admitted at once, from MaxConnections to 1048576 (default 1024); a command
	// over it waits briefly, then fails with fault.Overloaded.
	MaxOperations int
	// MaxSubscriptions caps live pub/sub subscriptions, from 1 to 65536 (default 64). It counts against
	// RedisSettings.MaxConnections.
	MaxSubscriptions int
	// ConnectTimeout bounds each dial and each connectivity check at startup; it must be positive (default 5s).
	ConnectTimeout time.Duration
	// StartupTimeout is how long the start waits for a server that is not reachable or still loads its data; zero
	// makes one attempt, a negative value is refused (default 15s).
	StartupTimeout time.Duration
	// OperationTimeout bounds each admitted command and is the pub/sub heartbeat interval; it must be positive
	// (default 5s).
	OperationTimeout time.Duration
	// PoolTimeout bounds the wait for a free pooled connection, within OperationTimeout; it must be positive
	// (default 5s).
	PoolTimeout time.Duration
	// MaxIdleTime replaces a connection that sat idle this long instead of reusing it; it must be positive
	// (default 5 minutes).
	MaxIdleTime time.Duration
	// MaxLifetime replaces a connection of this age instead of reusing it; it must be positive (default 30
	// minutes).
	MaxLifetime time.Duration
	// MaxValueBytes caps one cached value or publication payload, up to 512 MiB (default 1 MiB). A redis cache
	// store may not allow larger values than this.
	MaxValueBytes int
}

// RedisSettingsFromConfig converts Redis driver configuration to infrastructure settings.
func RedisSettingsFromConfig(c redis.Config) RedisConnectionSettings {
	return RedisConnectionSettings{Host: c.Host, Port: c.Port, Database: c.Database, User: c.User, Password: c.Password, TLS: c.TLS, MaxConnections: c.MaxConnections, MaxOperations: c.MaxOperations, MaxSubscriptions: c.MaxSubscriptions, ConnectTimeout: c.ConnectTimeout, StartupTimeout: c.StartupTimeout, OperationTimeout: c.OperationTimeout, PoolTimeout: c.PoolTimeout, MaxIdleTime: c.MaxIdleTime, MaxLifetime: c.MaxLifetime, MaxValueBytes: c.MaxValueBytes}
}

// DefaultRedisConnectionSettings returns default Redis connection settings.
func DefaultRedisConnectionSettings() RedisConnectionSettings {
	return RedisSettingsFromConfig(redis.DefaultConfig())
}

// Config converts infrastructure settings to Redis driver configuration.
func (s RedisConnectionSettings) Config() redis.Config {
	return redis.Config{Host: s.Host, Port: s.Port, Database: s.Database, User: s.User, Password: s.Password, TLS: s.TLS, MaxConnections: s.MaxConnections, MaxOperations: s.MaxOperations, MaxSubscriptions: s.MaxSubscriptions, ConnectTimeout: s.ConnectTimeout, StartupTimeout: s.StartupTimeout, OperationTimeout: s.OperationTimeout, PoolTimeout: s.PoolTimeout, MaxIdleTime: s.MaxIdleTime, MaxLifetime: s.MaxLifetime, MaxValueBytes: s.MaxValueBytes}
}

// Validate validates the derived Redis configuration.
func (s RedisConnectionSettings) Validate() error { return s.Config().Validate() }

// RedisConnections maps Redis connection names to settings.
type RedisConnections map[redis.ConnectionName]RedisConnectionSettings

// UnmarshalText decodes Redis connection settings, replacing the receiver only on success.
func (m *RedisConnections) UnmarshalText(data []byte) error {
	schema, err := RedisConnectionSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(redis.ConnectionName) RedisConnectionSettings { return DefaultRedisConnectionSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// RedisSettings configures named Redis connections, their default, and the total connection
// budget.
type RedisSettings struct {
	// Default names the connection that Services.RedisConnection returns and that an empty Redis reference
	// selects; it must be a key of a non-empty Connections.
	Default redis.ConnectionName
	// MaxConnections is the budget for the MaxConnections plus MaxSubscriptions of all connections together, from
	// 1 to 65536 (default 1024); assembly refuses to exceed it.
	MaxConnections int
	// Connections holds the named Redis connections; an empty map disables Redis and leaves Services.Redis nil.
	Connections RedisConnections `config:",secret"`
}

// DefaultRedisSettings returns Redis settings selecting the default name with a 1024-connection
// budget.
func DefaultRedisSettings() RedisSettings {
	return RedisSettings{Default: "default", MaxConnections: 1024}
}
