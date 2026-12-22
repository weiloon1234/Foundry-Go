package invalid

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

func invalid(ctx context.Context, db database.Executor) {
	_, _ = orm.FindMany(ctx, db, models.Users.Table, []int{1})
}
