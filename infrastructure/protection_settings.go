package infrastructure

import "github.com/weiloon1234/Foundry-Go/redis"

// ProtectionDriver selects the authority that counts rate limits or failed
// logins. The two authorities never stand in for each other.
type ProtectionDriver string

const (
	// NoProtection builds no store. It is the default, and the zero value means the same.
	NoProtection ProtectionDriver = "none"
	// MemoryProtection keeps the counters in this process. Every process counts
	// on its own, and a restart forgets them.
	MemoryProtection ProtectionDriver = "memory"
	// RedisProtection keeps the counters in the Redis connection named by
	// ProtectionSettings.Connection, or the default Redis connection when it is
	// empty, so all processes share them.
	RedisProtection ProtectionDriver = "redis"
)

// ProtectionSettings configures the application's rate-limit store or its
// login-lockout store.
type ProtectionSettings struct {
	// Driver selects the authority; none builds no store.
	Driver ProtectionDriver
	// Connection names the Redis connection of the redis driver; empty selects
	// the default. The memory driver refuses it, and none ignores it.
	Connection redis.ConnectionName
	// Capacity bounds the live entries of the memory driver, which needs a
	// positive value. Other drivers ignore it, so a deployment can switch a
	// memory default to redis by the driver alone.
	Capacity int
}

// DefaultProtectionSettings returns settings that build no store.
func DefaultProtectionSettings() ProtectionSettings {
	return ProtectionSettings{Driver: NoProtection}
}
