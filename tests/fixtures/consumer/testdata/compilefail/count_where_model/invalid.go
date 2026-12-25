package invalid

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
)

func invalid(ctx context.Context, db database.Executor) {
	var orders int64
	_, _ = rows.CountEach(ctx, db, models.Users.Query(), rows.CountWhere[models.Order](&orders))
}
