package infrastructure

import (
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/cloud/credentials"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/httpclient"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/redis"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// Provider identifies the provider that assembles Services. It depends on every other provider of the plan, so a
// module that requires it boots after them.
const Provider foundation.ProviderID = "foundry.infrastructure"

// ServicesKey resolves the *Services of a registered plan, for example foundation.Resolve(app.Services(),
// infrastructure.ServicesKey).
var ServicesKey = foundation.NewKey[*Services](string(Provider))

// Services supplies typed constructor dependencies. Disabled families have no
// registry. Default access is automatic and errors if that family is disabled.
type Services struct {
	// Databases holds the named PostgreSQL connections; nil when none is configured.
	Databases *database.Connections
	// Redis holds the named Redis connections; nil when none is configured.
	Redis *redis.Connections
	// Storage holds the named disks; nil when none is configured.
	Storage *storage.Registry
	// Caches holds the named cache stores; nil when none is configured.
	Caches *cache.Stores
	// Mailers holds the named mailers; nil when none is configured.
	Mailers *email.Mailers
	// Jobs holds the named job connections; nil when none is configured.
	Jobs *jobs.Connections
	// HTTPClients holds the named outbound HTTP clients; nil when none is configured.
	HTTPClients *httpclient.Clients
	// Brokers holds the named pub/sub brokers; nil when none is configured.
	Brokers *pubsub.Brokers
	// Realtime holds the named realtime connections; nil when none is configured.
	Realtime *websocket.Connections
	// Coordination is the lease manager; nil unless coordination is enabled. Leases returns a fault instead of
	// nil.
	Coordination *lease.Manager
	rateLimits   *ratelimit.Store
	lockouts     *lockout.Store
}

// Database returns the default database connection or a registry error.
func (s *Services) Database() (*database.DB, error) {
	if s == nil {
		return (*database.Connections)(nil).Default()
	}
	return s.Databases.Default()
}

// Cache returns the default cache store or a registry error.
func (s *Services) Cache() (*cache.Store, error) {
	if s == nil {
		return (*cache.Stores)(nil).Default()
	}
	return s.Caches.Default()
}

// Disk returns the default storage disk or a registry error.
func (s *Services) Disk() (*storage.Disk, error) {
	if s == nil {
		return (*storage.Registry)(nil).Default()
	}
	return s.Storage.Default()
}

// RedisConnection returns the default Redis connection or a registry error.
func (s *Services) RedisConnection() (*redis.Client, error) {
	if s == nil {
		return (*redis.Connections)(nil).Default()
	}
	return s.Redis.Default()
}

// DatabaseProvider returns the provider identifier for a named database connection.
func DatabaseProvider(name database.ConnectionName) foundation.ProviderID {
	return foundation.ProviderID("foundry.infrastructure.database." + string(name))
}

// DatabaseKey returns the typed service key for a named database connection.
func DatabaseKey(name database.ConnectionName) foundation.Key[*database.DB] {
	return foundation.NewKey[*database.DB](string(DatabaseProvider(name)))
}

// RedisProvider returns the provider identifier for a named Redis connection.
func RedisProvider(name redis.ConnectionName) foundation.ProviderID {
	return foundation.ProviderID("foundry.infrastructure.redis." + string(name))
}

// RedisKey returns the typed service key for a named Redis connection.
func RedisKey(name redis.ConnectionName) foundation.Key[*redis.Client] {
	return foundation.NewKey[*redis.Client](string(RedisProvider(name)))
}

// DiskProvider returns the provider identifier for a named storage disk.
func DiskProvider(name storage.DiskID) foundation.ProviderID {
	return foundation.ProviderID("foundry.infrastructure.disk." + string(name))
}

// DiskKey returns the typed service key for a named storage disk.
func DiskKey(name storage.DiskID) foundation.Key[*storage.Disk] {
	return foundation.NewKey[*storage.Disk](string(DiskProvider(name)))
}

// CacheProvider returns the provider identifier for a named cache store.
func CacheProvider(name cache.StoreName) foundation.ProviderID {
	return foundation.ProviderID("foundry.infrastructure.cache." + string(name))
}

// CacheKey returns the typed service key for a named cache store.
func CacheKey(name cache.StoreName) foundation.Key[*cache.Store] {
	return foundation.NewKey[*cache.Store](string(CacheProvider(name)))
}

// CredentialProvider returns the provider identifier for named credentials.
func CredentialProvider(name credentials.Name) foundation.ProviderID {
	return foundation.ProviderID("foundry.infrastructure.credentials." + string(name))
}

// CredentialKey returns the typed service key for a named credential provider.
func CredentialKey(name credentials.Name) foundation.Key[credentials.Provider] {
	return foundation.NewKey[credentials.Provider](string(CredentialProvider(name)))
}
