package postgres

import (
	"context"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// RoutingConfig owns typed primary/read endpoints and their combined process
// connection ceiling. Read omission keeps single-pool behavior. Credentials and
// TLS configuration retain Config's explicit ownership and redaction rules.
//
// SlowQueryThreshold, when positive, logs statements on either endpoint that
// take at least that long through the application logger (see
// database.WithSlowQueryThreshold); zero disables slow-statement logging.
//
// StickyReadWindow, when positive with a read endpoint, routes reads in a
// database.StickyReads request scope to the primary for that long after a
// write (see database.WithStickyReads).
type RoutingConfig struct {
	// Primary is the endpoint for writes, transactions and sessions, and for reads when Read is unset.
	Primary Config
	// Read optionally adds a replica for routed reads, such as generated SELECTs run on the DB. Opening fails when
	// it is unreachable; there is no fallback to Primary.
	Read value.Optional[Config]
	// MaxConnections caps the sum of the Primary and Read Pool.MaxOpen values; it must be positive and at least
	// that sum.
	MaxConnections int
	// SlowQueryThreshold logs statements taking at least this long; zero disables it. RoutedModule uses the
	// application logger. With OpenRouted a positive value also needs database.WithSlowQueryLog, or opening fails.
	SlowQueryThreshold time.Duration
	// StickyReadWindow keeps reads made with a database.StickyReads context on Primary for this long after a write.
	// Zero disables it, negative is refused, and without Read it has no effect.
	StickyReadWindow time.Duration
}

// Validate checks both configured endpoints, timing settings and their combined connection bound.
func (c RoutingConfig) Validate() error {
	if err := c.Primary.Validate(); err != nil {
		return err
	}
	if c.SlowQueryThreshold < 0 {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL slow query threshold cannot be negative")
	}
	if c.StickyReadWindow < 0 {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL sticky read window cannot be negative")
	}
	if c.MaxConnections <= 0 || c.Primary.Pool.MaxOpen > c.MaxConnections {
		return safeerror.NewFault(fault.Invalid, "PostgreSQL primary pool exceeds the combined connection bound")
	}
	if read, configured := c.Read.Get(); configured {
		if err := read.Validate(); err != nil {
			return err
		}
		if read.Pool.MaxOpen > c.MaxConnections-c.Primary.Pool.MaxOpen {
			return safeerror.NewFault(fault.Invalid, "PostgreSQL primary and read pools exceed the combined connection bound")
		}
	}
	return nil
}

func (c RoutingConfig) snapshot() RoutingConfig {
	c.Primary = c.Primary.snapshot()
	if read, configured := c.Read.Get(); configured {
		c.Read = value.Set(read.snapshot())
	}
	return c
}

func (c RoutingConfig) options(options []database.Option) []database.Option {
	result := slices.Clone(options)
	result = append(result, database.WithConnectionLimit(c.MaxConnections))
	if c.SlowQueryThreshold > 0 {
		result = append(result, database.WithSlowQueryThreshold(c.SlowQueryThreshold))
	}
	if c.StickyReadWindow > 0 {
		result = append(result, database.WithStickyReads(c.StickyReadWindow))
	}
	if read, configured := c.Read.Get(); configured {
		result = append(result, database.WithReadPool(func() (database.Adapter, error) { return New(read) }, read.Pool, c.MaxConnections))
	}
	return result
}

// OpenRouted verifies both configured endpoints before returning an owned DB.
// A configured replica startup failure closes both pools and returns no DB.
func OpenRouted(ctx context.Context, config RoutingConfig, options ...database.Option) (*database.DB, error) {
	config = config.snapshot()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return Open(ctx, config.Primary, config.options(options)...)
}

// RoutedModule preserves the ordinary *database.DB service key, model observers
// and application clock. Both pools share the module's startup and shutdown.
// Construction is pure; dependency availability is checked during boot.
func RoutedModule(name foundation.ProviderID, key foundation.Key[*database.DB], config RoutingConfig, options ...database.Option) foundation.Module {
	config = config.snapshot()
	return database.Module(name, key, func() (database.Adapter, error) {
		if err := config.Validate(); err != nil {
			return database.Adapter{}, err
		}
		return New(config.Primary)
	}, config.Primary.Pool, config.options(options)...)
}
