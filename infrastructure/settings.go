// Package infrastructure assembles configured, named services over Foundry's
// existing providers. Configuration and graph validation are pure; resources are
// acquired only when the containing application boots.
package infrastructure

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	cachefile "github.com/weiloon1234/Foundry-Go/cache/file"
	cachepg "github.com/weiloon1234/Foundry-Go/cache/postgres"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/cloud/credentials"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/logging"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
)

// Settings enables each named family by supplying a nonempty collection. Its
// Default names an existing entry; omitted backend references select that
// default. Coordination is enabled by its Enabled field, and RateLimits and
// Lockouts by their Driver.
//
//foundry:config
type Settings struct {
	// Namespace is the application and environment (default app and development) from which backend namespaces are
	// derived. Its environment also decides whether a job connection without its own namespace may use a
	// process-local driver.
	Namespace keyspace.Namespace
	// Database configures the named PostgreSQL connections.
	Database DatabaseSettings
	// Redis configures the named Redis connections, which the redis drivers of other families borrow.
	Redis RedisSettings
	// Storage configures the named disks.
	Storage StorageSettings
	// Cache configures the named cache stores.
	Cache CachesSettings
	// Mail configures the named mailers.
	Mail MailSettings
	// Jobs configures the named job connections.
	Jobs JobsSettings
	// HTTPClients configures the named outbound HTTP clients.
	HTTPClients HTTPClientsSettings
	// PubSub configures the named pub/sub brokers.
	PubSub PubSubSettings
	// Realtime configures the named realtime connections.
	Realtime RealtimeSettings
	// Coordination configures the optional lease manager.
	Coordination CoordinationSettings
	// Credentials holds the named cloud credential sources that cloud disks and SES mailers refer to.
	Credentials CredentialSources `config:",secret"`
	// RateLimits configures the store behind Services.RateLimits; off by default.
	RateLimits ProtectionSettings
	// Lockouts configures the store behind Services.Lockouts; off by default.
	Lockouts ProtectionSettings
}

// DefaultSettings returns infrastructure defaults for the development application namespace.
func DefaultSettings() Settings {
	return Settings{Namespace: keyspace.Namespace{Application: "app", Environment: "development"}, Database: DefaultDatabaseSettings(), Redis: DefaultRedisSettings(), Storage: DefaultStorageSettings(), Cache: DefaultCachesSettings(), Mail: DefaultMailSettings(), Jobs: DefaultJobsSettings(), HTTPClients: DefaultHTTPClientsSettings(), PubSub: DefaultPubSubSettings(), Realtime: DefaultRealtimeSettings(), Coordination: DefaultCoordinationSettings(), RateLimits: DefaultProtectionSettings(), Lockouts: DefaultProtectionSettings()}
}

type options struct {
	storageCredentials map[credentials.Name]struct{}
	rehearsal          storage.Rehearsal
	clock              clock.Clock
	logger             *slog.Logger
	mailDrivers        map[MailDriver]email.Driver
	credentials        map[credentials.Name]credentials.Provider
	redisStores        []RedisStore
	encryption         *encryption.Keyring
	statementDetector  *database.StatementDetector
	queryObserver      database.QueryObserver
}

// Option applies configuration to infrastructure planning.
type Option func(*options) error

// WithClock sets the infrastructure clock, rejecting nil.
func WithClock(source clock.Clock) Option {
	return func(o *options) error {
		if nilvalue.Is(source) {
			return safeerror.NewFault(fault.Invalid, "infrastructure clock is nil")
		}
		o.clock = source
		return nil
	}
}

// WithDatabaseEncryption gives every configured database connection the key
// ring that encrypted model fields (database/encrypted) seal and open with.
func WithDatabaseEncryption(keys *encryption.Keyring) Option {
	return func(o *options) error {
		if keys == nil {
			return safeerror.NewFault(fault.Invalid, "database encryption key ring is nil")
		}
		if err := keys.Validate(); err != nil {
			return err
		}
		o.encryption = keys
		return nil
	}
}

// WithCredentials installs an explicitly borrowed rotating provider. Its caller
// owns lifecycle and keeps it alive until the whole application has drained.
func WithCredentials(name credentials.Name, provider credentials.Provider) Option {
	return func(o *options) error {
		if _, used := o.storageCredentials[name]; o.storageCredentials != nil && !used {
			return nil
		}
		if err := name.Validate(); err != nil {
			return err
		}
		if nilvalue.Is(provider) {
			return safeerror.NewFault(fault.Invalid, "cloud credential provider is nil")
		}
		if _, ok := o.credentials[name]; ok {
			return safeerror.NewFault(fault.Duplicate, "cloud credential provider is duplicated")
		}
		o.credentials[name] = provider
		return nil
	}
}

// Plan holds prepared infrastructure configuration and providers.
type Plan struct {
	settings    Settings
	options     options
	providers   []foundation.Provider
	redisStores []resolvedRedisStore
}

// Configure freezes a settings snapshot and constructs provider definitions. It
// does not open files, retrieve credentials, connect pools or execute migrations.
func Configure(settings Settings, optionsList ...Option) (*Plan, error) {
	o := options{clock: clock.System{}, logger: logging.JSON(os.Stderr, logging.Options{}), mailDrivers: make(map[MailDriver]email.Driver), credentials: make(map[credentials.Name]credentials.Provider)}
	for _, option := range optionsList {
		if option == nil {
			return nil, safeerror.NewFault(fault.Invalid, "nil infrastructure option")
		}
		if err := option(&o); err != nil {
			return nil, err
		}
	}
	schema, err := SettingsConfigSchema()
	if err != nil {
		return nil, err
	}
	owned, _, err := schema.Load(settings, config.Inputs[Settings]{})
	if err != nil {
		return nil, err
	}
	p := &Plan{settings: owned, options: o}
	if err = p.validate(); err != nil {
		return nil, err
	}
	if err = p.resolveRedisStores(); err != nil {
		return nil, err
	}
	p.assemble()
	return p, nil
}

// ConfigureStorage plans only disks and the credentials they use, leaving out every
// other service and the application's Redis-backed stores. Deployment checks use it
// so a problem elsewhere can't fail a storage check.
func ConfigureStorage(settings Settings, optionsList ...Option) (*Plan, error) {
	selected := DefaultSettings()
	selected.Namespace, selected.Storage = settings.Namespace, settings.Storage
	selected.Credentials = make(CredentialSources)
	used := make(map[credentials.Name]struct{})
	for _, disk := range selected.Storage.Disks {
		switch disk.Driver {
		case S3Disk, R2Disk, CompatibleDisk:
			name := disk.Cloud.Credentials
			if name != "" {
				used[name] = struct{}{}
				if source, ok := settings.Credentials[name]; ok {
					selected.Credentials[name] = source
				}
			}
		}
	}
	selectCredentials := func(o *options) error {
		o.storageCredentials = used
		return nil
	}
	withoutRedisStores := func(o *options) error {
		o.redisStores = nil
		return nil
	}
	return Configure(selected, append(append([]Option{selectCredentials}, optionsList...), withoutRedisStores)...)
}

// Providers returns a fresh declaration slice. Every registration constructs
// independent services, so the same plan may be used by independent applications.
func (p *Plan) Providers() []foundation.Provider {
	if p == nil {
		return nil
	}
	return slices.Clone(p.providers)
}

// Register registers the plan's providers with the supplied builder.
func (p *Plan) Register(builder *foundation.Builder) *foundation.Builder {
	return builder.Register(p.Providers()...)
}
func keys[K ~string, V any](values map[K]V) []K { return slices.Sorted(maps.Keys(values)) }

// settingPath spells a setting as application.Settings holds it, and so as a
// configuration file names it below the application's own section.
func settingPath[V any](field config.Key[Settings, V]) string { return "services." + field.Name() }

// located puts the setting that a check looked at before the check's own text,
// unless that text names it already. Every check is one of the framework, so its
// text holds no configured value.
func located(setting string, err error) error {
	if err == nil || setting == "" || strings.Contains(err.Error(), setting) {
		return err
	}
	return safeerror.Owned(setting+": "+err.Error(), err)
}

func selection[N namedservice.Name, V any, M ~map[N]V](field config.Key[Settings, N], collection config.Key[Settings, M], selected N, values M) error {
	if len(values) > namedservice.MaxEntries {
		return safeerror.NewFault(fault.Invalid, "too many entries in "+settingPath(collection))
	}
	if len(values) == 0 {
		return nil
	}
	if err := selected.Validate(); err != nil {
		return located(settingPath(field), err)
	}
	if _, ok := values[selected]; !ok {
		return namedservice.Unknown(settingPath(field), selected, settingPath(collection))
	}
	for _, name := range keys(values) {
		if err := name.Validate(); err != nil {
			return located(settingPath(collection), err)
		}
	}
	return nil
}
func (p *Plan) validate() (err error) {
	s := &p.settings
	// place is the setting that the current check looks at.
	var place string
	defer func() { err = located(place, err) }()
	if err := s.Namespace.Validate(); err != nil {
		return err
	}
	fields := SettingsConfigKeys()
	for _, err := range []error{
		selection(fields.Database.Default, fields.Database.Connections, s.Database.Default, s.Database.Connections),
		selection(fields.Redis.Default, fields.Redis.Connections, s.Redis.Default, s.Redis.Connections),
		selection(fields.Storage.Default, fields.Storage.Disks, s.Storage.Default, s.Storage.Disks),
		selection(fields.Cache.Default, fields.Cache.Stores, s.Cache.Default, s.Cache.Stores),
	} {
		if err != nil {
			return err
		}
	}
	remaining := s.Database.MaxConnections
	if len(s.Database.Connections) > 0 && (remaining <= 0 || remaining > 65536) {
		return safeerror.NewFault(fault.Invalid, "invalid total database connection budget")
	}
	if s.Database.SlowQueryThreshold < 0 {
		return safeerror.NewFault(fault.Invalid, settingPath(fields.Database.SlowQueryThreshold)+" must not be negative")
	}
	for _, name := range keys(s.Database.Connections) {
		c := s.Database.Connections[name]
		connection := settingPath(fields.Database.Connections) + "." + string(name)
		place = connection + ".primary"
		if err := c.Primary.Config().Validate(); err != nil {
			return err
		}
		if c.ReadEnabled {
			place = connection + ".read"
			if err := c.Read.Config().Validate(); err != nil {
				return err
			}
		}
		place = connection
		if err := c.Validate(); err != nil {
			return err
		}
		if c.MaxConnections > remaining {
			return safeerror.NewFault(fault.Invalid, "max_connections of all connections exceed "+settingPath(fields.Database.MaxConnections))
		}
		remaining -= c.MaxConnections
	}
	place = ""
	remaining = s.Redis.MaxConnections
	if len(s.Redis.Connections) > 0 && (remaining <= 0 || remaining > 65536) {
		return safeerror.NewFault(fault.Invalid, "invalid total Redis connection budget")
	}
	for _, name := range keys(s.Redis.Connections) {
		c := s.Redis.Connections[name]
		place = settingPath(fields.Redis.Connections) + "." + string(name)
		if err := c.Validate(); err != nil {
			return err
		}
		if c.MaxConnections > remaining || c.MaxSubscriptions > remaining-c.MaxConnections {
			return safeerror.NewFault(fault.Invalid, "max_connections and max_subscriptions of all connections exceed "+settingPath(fields.Redis.MaxConnections))
		}
		remaining -= c.MaxConnections + c.MaxSubscriptions
	}
	place = ""
	if len(s.Credentials)+len(p.options.credentials) > namedservice.MaxEntries {
		return safeerror.NewFault(fault.Invalid, "too many credential sources")
	}
	for _, name := range keys(s.Credentials) {
		if err := name.Validate(); err != nil {
			return err
		}
		place = settingPath(fields.Credentials) + "." + string(name)
		if err := s.Credentials[name].Validate(); err != nil {
			return err
		}
		if _, ok := p.options.credentials[name]; ok {
			return safeerror.NewFault(fault.Duplicate, "cloud credential source is duplicated")
		}
	}
	place = ""
	for name := range p.options.rehearsal.Disks() {
		disk, ok := s.Storage.Disks[name]
		if ok && disk.Driver != CompatibleDisk {
			return storage.Failure(storage.Invalid, storage.OpenOperation, storage.NotApplicable, nil)
		}
	}
	for _, name := range keys(s.Storage.Disks) {
		disk := s.Storage.Disks[name]
		place = settingPath(fields.Storage.Disks) + "." + string(name)
		if err := disk.Config.Validate(); err != nil {
			return err
		}
		switch disk.Driver {
		case LocalDisk:
			c := local.DefaultConfig(disk.Local.Root)
			c.Clock = p.options.clock
			c.MaxObjectBytes = disk.Config.MaxObjectBytes
			c.MaxScan = disk.Local.MaxScan
			c.Staging = disk.Local.Staging
			if c.Staging.MaxActive >= disk.Config.MaxActive {
				return safeerror.NewFault(fault.Invalid, "local staging must reserve small operation capacity")
			}
			c.Sync = disk.Local.Sync
			if err := c.Validate(); err != nil {
				return err
			}
		case S3Disk, R2Disk, CompatibleDisk:
			var provider credentials.Provider
			if disk.Cloud.Credentials != "" {
				provider = p.options.credentials[disk.Cloud.Credentials]
				if provider == nil {
					c, ok := s.Credentials[disk.Cloud.Credentials]
					if !ok {
						return namedservice.Unknown(place+".cloud.credentials", disk.Cloud.Credentials, settingPath(fields.Credentials))
					}
					if (disk.Driver == R2Disk || disk.Driver == CompatibleDisk) && c.Mode == credentials.Chain {
						return safeerror.NewFault(fault.Invalid, "R2 and S3-compatible disks require explicit non-chain credentials")
					}
				}
				provider = credentials.ProviderFunc(func(context.Context) (credentials.Value, error) {
					return credentials.Value{}, safeerror.NewFault(fault.Internal, "validation-only credentials")
				})
			}
			config, err := disk.cloudConfig(provider)
			if err != nil {
				return err
			}
			if err := config.WithRehearsal(name, p.options.rehearsal).Validate(); err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be local, s3, r2 or s3_compatible")
		}
	}
	for _, name := range keys(s.Cache.Stores) {
		c := s.Cache.Stores[name]
		place = settingPath(fields.Cache.Stores) + "." + string(name)
		c.Config.Namespace = p.namespace(c.Config.Namespace, string(name))
		if c.Leases.Namespace == (keyspace.Namespace{}) {
			c.Leases.Namespace = c.Config.Namespace
		}
		if err := c.Config.Validate(); err != nil {
			return err
		}
		switch c.Driver {
		case NullCache:
		case MemoryCache:
			if err := c.Memory.Validate(); err != nil {
				return err
			}
		case RedisCache:
			if c.Redis == "" {
				c.Redis = s.Redis.Default
			}
			r, ok := s.Redis.Connections[c.Redis]
			if !ok {
				return namedservice.Unknown(place+".redis", c.Redis, settingPath(fields.Redis.Connections))
			}
			if c.Config.MaxValueBytes > r.MaxValueBytes {
				return safeerror.NewFault(fault.Invalid, "cache exceeds Redis value bound")
			}
		case FileCache:
			f := c.fileConfig(p.options.clock, p.options.logger)
			if err := f.Validate(); err != nil {
				return err
			}
		case PostgresCache:
			if c.Database == "" {
				c.Database = s.Database.Default
			}
			if _, ok := s.Database.Connections[c.Database]; !ok {
				return namedservice.Unknown(place+".database", c.Database, settingPath(fields.Database.Connections))
			}
			f := c.postgresConfig(p.options.clock, p.options.logger)
			if err := f.Validate(); err != nil {
				return err
			}
		default:
			return safeerror.NewFault(fault.Invalid, "driver must be null, memory, redis, file or postgres")
		}
		if c.Require.DistributedFills {
			if c.Driver != RedisCache {
				return safeerror.NewFault(fault.Invalid, "distributed cache fills require Redis")
			}
			if err := c.Leases.Validate(); err != nil {
				return err
			}
			if c.Leases.Namespace != c.Config.Namespace {
				return safeerror.NewFault(fault.Invalid, "cache fill namespace mismatch")
			}
		}
		if (c.Driver == FileCache || c.Driver == PostgresCache) && (c.Require.Tags || c.Require.Batches) {
			return safeerror.NewFault(fault.Invalid, "persistent cache does not support requested tags or batches")
		}
		s.Cache.Stores[name] = c
	}
	place = ""
	return p.validateSupporting()
}
func (c CacheSettings) fileConfig(source clock.Clock, logger *slog.Logger) cachefile.Config {
	return cachefile.Config{Root: c.File.Root, MaxEntries: c.File.MaxEntries, MaxBytes: c.File.MaxBytes, MaxValueBytes: c.Config.MaxValueBytes, Sync: c.File.Sync, Clock: source, PruneInterval: c.File.PruneInterval, Logger: logger}
}

// postgresConfig uses PostgreSQL's own clock for expiry unless the application
// injected a non-system clock (deterministic tests), which it then keeps using.
func (c CacheSettings) postgresConfig(source clock.Clock, logger *slog.Logger) cachepg.Config {
	var expiry clock.Clock
	if _, system := source.(clock.System); !system {
		expiry = source
	}
	return cachepg.Config{Schema: c.Postgres.Schema, MaxEntries: c.Postgres.MaxEntries, MaxBytes: c.Postgres.MaxBytes, MaxValueBytes: c.Config.MaxValueBytes, Clock: expiry, PruneInterval: c.Postgres.PruneInterval, Logger: logger}
}

// Validate runs Configure without options and discards the plan. Settings that
// need an option, such as a custom credential provider or mail driver, must be
// checked with Configure instead.
func (s Settings) Validate() error { _, err := Configure(s); return err }

// Plans retain configuration privately; formatting must not reflect through
// those private fields and bypass nested secret.String formatting.
func (Plan) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("infrastructure plan")) }

// LogValue returns a fixed log label without exposing plan configuration.
func (Plan) LogValue() slog.Value { return slog.StringValue("infrastructure plan") }

// WithLogger borrows the containing application's structured logger.
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) error {
		if logger == nil {
			return safeerror.NewFault(fault.Invalid, "infrastructure logger is nil")
		}
		o.logger = logger
		return nil
	}
}

// WithMailDriver extends configured mailers with one borrowed driver. Its owner
// must outlive application shutdown. Built-in driver names cannot be replaced.
func WithMailDriver(name MailDriver, driver email.Driver) Option {
	return func(o *options) error {
		if err := namedservice.Validate(string(name)); err != nil {
			return err
		}
		if builtInMailDriver(name) || nilvalue.Is(driver) {
			return safeerror.NewFault(fault.Invalid, "custom mail driver requires a distinct name and instance")
		}
		if _, ok := o.mailDrivers[name]; ok {
			return safeerror.NewFault(fault.Duplicate, "custom mail driver already registered")
		}
		if len(o.mailDrivers) >= namedservice.MaxEntries {
			return safeerror.NewFault(fault.Invalid, "too many custom mail drivers")
		}
		o.mailDrivers[name] = driver
		return nil
	}
}

// WithStatementDetector installs one borrowed detector on every named database.
// Defaults still alias their named pool; no additional pool is constructed.
func WithStatementDetector(detector *database.StatementDetector) Option {
	return func(o *options) error {
		if detector == nil {
			return safeerror.NewFault(fault.Invalid, "statement detector is nil")
		}
		if o.statementDetector != nil {
			return safeerror.NewFault(fault.Invalid, "statement detector already configured")
		}
		o.statementDetector = detector
		return nil
	}
}

// WithQueryObserver installs one borrowed observer on all configured database pools.
// Nil or repeated observers are invalid, as with database.WithQueryObserver.
// Example: infrastructure.Configure(settings, infrastructure.WithQueryObserver(observer)).
func WithQueryObserver(observer database.QueryObserver) Option {
	return func(o *options) error {
		if observer == nil {
			return safeerror.NewFault(fault.Invalid, "database query observer cannot be nil")
		}
		if o.queryObserver != nil {
			return safeerror.NewFault(fault.Invalid, "database query observer is already configured")
		}
		o.queryObserver = observer
		return nil
	}
}

// WithRehearsal applies only the immutable disk grants read by deployment.LoadBindings.
func WithRehearsal(grant storage.Rehearsal) Option {
	return func(o *options) error { o.rehearsal = grant; return nil }
}
