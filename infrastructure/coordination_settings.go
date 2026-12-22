package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/redis"
)

// CoordinationDriver selects a coordination implementation.
type CoordinationDriver string

const (
	// MemoryCoordination keeps leases in process memory, so they exclude only holders in the same process.
	MemoryCoordination CoordinationDriver = "memory"
	// RedisCoordination keeps leases in the Redis connection named by CoordinationSettings.Redis, or the
	// default Redis connection when it is empty.
	RedisCoordination CoordinationDriver = "redis"
)

// CoordinationSettings configures coordination enablement, backend, leases, and capacity.
type CoordinationSettings struct {
	// Enabled turns coordination on; when false the other fields are ignored and Services.Leases returns
	// fault.Missing.
	Enabled bool
	// Driver selects MemoryCoordination (the default) or RedisCoordination.
	Driver CoordinationDriver
	// Redis names the Redis connection of the redis driver; empty selects the default connection. The memory
	// driver ignores it.
	Redis redis.ConnectionName
	// Config holds the lease limits. An empty Config.Namespace becomes the application namespace with
	// ".coordination" added to its application.
	Config lease.Config
	// MaxEntries caps the leases the memory driver holds at once, from 1 to 1048576 (default 4096); acquiring
	// above it fails with fault.Conflict. The redis driver ignores it.
	MaxEntries int
}

// DefaultCoordinationSettings returns default settings for in-memory coordination.
func DefaultCoordinationSettings() CoordinationSettings {
	return CoordinationSettings{Driver: MemoryCoordination, Config: lease.DefaultConfig(keyspace.Namespace{}), MaxEntries: 4096}
}
