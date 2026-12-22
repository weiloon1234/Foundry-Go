package application

import (
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// IdempotencySettings configures the idempotency store and its database connection.
type IdempotencySettings struct {
	// Enabled registers the idempotency store and its migrations; idempotent operations need it.
	Enabled bool
	// Database holds claims and outcomes; an operation writes through this store's transaction. Empty selects
	// the default connection.
	Database database.ConnectionName
	// Config bounds claims, sizes and retention, and names the table's schema (default public).
	Config idempotency.Config
}

// DefaultIdempotencySettings returns default idempotency store settings.
func DefaultIdempotencySettings() IdempotencySettings {
	return IdempotencySettings{Config: idempotency.DefaultConfig()}
}

// IdempotencyProvider names the module that registers the idempotency store under IdempotencyKey. It exists
// only when features.idempotency is enabled.
const IdempotencyProvider foundation.ProviderID = "foundry.application.idempotency"

// IdempotencyKey resolves the idempotency store; it exists only when features.idempotency is enabled.
// Services.Idempotency resolves it.
var IdempotencyKey = foundation.NewKey[*idempotency.Store](string(IdempotencyProvider))

func registerIdempotency(builder *foundation.Builder, settings IdempotencySettings, namespace keyspace.Namespace) {
	if !settings.Enabled {
		return
	}
	builder.Register(idempotency.Module(IdempotencyProvider, IdempotencyKey, []foundation.ProviderID{infrastructure.DatabaseProvider(settings.Database)}, func(r foundation.Resolver) (*idempotency.Store, error) {
		db, err := foundation.Resolve(r, infrastructure.DatabaseKey(settings.Database))
		if err != nil {
			return nil, err
		}
		return idempotency.New(db, namespace, settings.Config)
	}))
}

// Idempotency resolves the application's idempotency store.
func (s Services) Idempotency() (*idempotency.Store, error) { return Resolve(s, IdempotencyKey) }
