package infrastructure

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/cache"
	cachefile "github.com/weiloon1234/Foundry-Go/cache/file"
	"github.com/weiloon1234/Foundry-Go/cache/memory"
	cachepg "github.com/weiloon1234/Foundry-Go/cache/postgres"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/redis"
)

// CacheDriver selects a cache implementation.
type CacheDriver string

const (
	// MemoryCache keeps entries in process memory within the CacheSettings.Memory limits; each process has its own
	// entries and a restart loses them.
	MemoryCache CacheDriver = "memory"
	// RedisCache stores entries in the Redis connection the store names, or the default Redis connection
	// when it names none.
	RedisCache CacheDriver = "redis"
	// FileCache keeps entries as files under FileCacheSettings.Root on a local filesystem. It has no tags, batches
	// or distributed fills.
	FileCache CacheDriver = "file"
	// PostgresCache keeps entries in a PostgreSQL table that the migrations of Plan.Migrations create; boot never
	// runs them. It has no tags, batches or distributed fills.
	PostgresCache CacheDriver = "postgres"
	// NullCache retains nothing: reads miss and Remember always loads. It
	// supports every capability requirement except distributed fills.
	NullCache CacheDriver = "null"
)

// FileCacheSettings configures the file adapter. PruneInterval runs automatic
// reclamation of expired records while the application is started (default
// one minute); zero disables it.
type FileCacheSettings struct {
	// Root is the absolute path of an existing trusted directory, required by the file driver. It must be empty on
	// first use or already initialized by a file cache; Start refuses any other directory.
	Root string
	// MaxEntries caps the stored records, from 1 to 1000000 (default 10000). A write that still does not fit after
	// expired records are reclaimed fails with fault.Invalid, as does one that does not fit and cannot reclaim them
	// right then (see cache/file.Config).
	MaxEntries int
	// MaxBytes caps the bytes of the record files, envelopes included, from 1 to 1 TiB (default 64 MiB). Processes
	// sharing a root can overshoot briefly.
	MaxBytes int64
	// Sync flushes files and directories to disk before a change is acknowledged; DefaultCacheSettings sets true.
	Sync bool
	// PruneInterval is from 1s to 24h when it is not zero.
	PruneInterval time.Duration
}

// PostgresCacheSettings configures the PostgreSQL adapter. PruneInterval runs
// automatic deletion of expired rows while started; zero disables it.
type PostgresCacheSettings struct {
	// Schema is the PostgreSQL schema of the cache table (default public). Settings.WithDatabaseScopes replaces
	// public or empty with the schema of the selected connection.
	Schema string
	// MaxEntries caps the stored rows, from 1 to 1000000 (default 10000). A write that still does not fit after
	// expired rows are reclaimed fails with fault.Invalid, as does one that does not fit and cannot reclaim them
	// right then (see cache/postgres.Config).
	MaxEntries int
	// MaxBytes caps the estimated stored bytes, from 1 to 1 TiB (default 64 MiB). Processes sharing the table can
	// overshoot briefly.
	MaxBytes int64
	// PruneInterval is from 1s to 24h when it is not zero (default one minute).
	PruneInterval time.Duration
}

// CacheSettings chooses an adapter while domain declarations keep their types.
// An omitted Redis/Database reference selects that family's configured default.
//
//foundry:config
type CacheSettings struct {
	// Driver selects the adapter; DefaultCacheSettings uses MemoryCache.
	Driver CacheDriver
	// Config holds the limits every driver obeys. An empty Config.Namespace becomes the application namespace with
	// the store name added to its application.
	Config cache.Config
	// Memory bounds the memory driver; other drivers ignore it.
	Memory memory.Config
	// File configures the file driver; other drivers ignore it.
	File FileCacheSettings
	// Postgres configures the postgres driver. Its Schema also places the cache migration target of a store with
	// another driver.
	Postgres PostgresCacheSettings
	// Redis names the connection of the redis driver; empty selects the default Redis connection.
	Redis redis.ConnectionName
	// Database names the connection of the postgres driver; empty selects the default database connection.
	Database database.ConnectionName
	// Require lists capabilities the store must have, and assembly fails when the driver lacks one.
	// DistributedFills needs the redis driver and turns on cross-process fill leases.
	Require cache.Requirements
	// Leases configures the fill leases and is used only with Require.DistributedFills. An empty Leases.Namespace
	// takes the cache namespace; a different one is refused.
	Leases lease.Config
	// Coordination sets the duration of a fill lease and the wait for one; it is used only with
	// Require.DistributedFills.
	Coordination cache.CoordinationConfig
}

// DefaultCacheSettings returns default cache driver, backend, lease, and coordination settings.
func DefaultCacheSettings() CacheSettings {
	f, p := cachefile.DefaultConfig(""), cachepg.DefaultConfig()
	return CacheSettings{Driver: MemoryCache, Config: cache.DefaultConfig(keyspace.Namespace{}), Memory: memory.DefaultConfig(), File: FileCacheSettings{MaxEntries: f.MaxEntries, MaxBytes: f.MaxBytes, Sync: f.Sync, PruneInterval: f.PruneInterval}, Postgres: PostgresCacheSettings{Schema: p.Schema, MaxEntries: p.MaxEntries, MaxBytes: p.MaxBytes, PruneInterval: p.PruneInterval}, Leases: lease.DefaultConfig(keyspace.Namespace{}), Coordination: cache.DefaultCoordinationConfig()}
}

// CacheStores maps cache store names to settings.
type CacheStores map[cache.StoreName]CacheSettings

// UnmarshalText decodes cache store settings, replacing the receiver only on success.
func (m *CacheStores) UnmarshalText(data []byte) error {
	schema, err := CacheSettingsConfigSchema()
	if err != nil {
		return err
	}
	values, err := config.DecodeTable(string(data), schema, func(cache.StoreName) CacheSettings { return DefaultCacheSettings() }, nil)
	if err != nil {
		return err
	}
	*m = values
	return nil
}

// CachesSettings configures named cache stores and their default.
type CachesSettings struct {
	// Default names the store that Services.Cache returns; it must be a key of a non-empty Stores.
	Default cache.StoreName
	// Stores holds the named cache stores; an empty map disables caching and leaves Services.Caches nil.
	Stores CacheStores
}

// DefaultCachesSettings returns cache settings selecting the default store name.
func DefaultCachesSettings() CachesSettings { return CachesSettings{Default: "default"} }
