package ormauth

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Provider resolves a model of table by its primary key on db's primary pool,
// within the table query's ordinary visibility, so a soft-deleted or scoped-out
// row is missing. eligible checks current account state and is mandatory. The
// model's FoundryIdentity must name this table and key. A nil database is
// refused where the provider is validated or registered.
//
// Example: ormauth.Provider("identity.users", db, models.Users.Table, activeUser)
func Provider[M model.Identifiable, K comparable](name auth.ProviderName, db *database.DB, table orm.Table[M, K], eligible func(context.Context, M) (bool, error)) auth.Provider[M, K] {
	if db == nil {
		return auth.FoundryRefusedProvider[M, K](name, "the ORM provider requires a database", sqlowner.Metadata())
	}
	primary := db.Primary()
	reference := orm.IdentityOf(table, table.Key()).ReferenceOf(*new(M))
	return auth.DefineProvider(name, reference, func(ctx context.Context, id K) (value.Optional[M], error) {
		return orm.Find(ctx, primary, table, id)
	}, eligible)
}
