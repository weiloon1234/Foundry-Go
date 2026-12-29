// Package guessednames compiles the examples of
// docs/guides/names-you-might-guess.md.
package guessednames

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/decimal"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

func conditions(email string, statuses []models.Status) orm.Query[models.User] {
	// doc-example:begin guessed-conditions
	u, orders := models.Users, models.UserLinks.Orders
	q := u.Query().
		// where("email", v), Users.Email.Eq(v)
		Where(orm.Eq(u.Email, email)).
		// whereIn
		Where(orm.In(u.Status, statuses...)).
		// whereBetween
		Where(orm.Between(u.Age, 18, 65)).
		// whereNull, on a nullable column only
		Where(orm.IsNull(u.Nickname)).
		// orWhere
		Where(orm.Or(orm.Eq(u.Level, models.LevelAdvanced), orm.Gte(u.Age, 40))).
		// whereHas
		Where(orm.Has(orders.Where(orm.Gte(models.Orders.TotalCents, 100)))).
		// whereDoesntHave
		Where(orm.Not(orm.Has(orders.Where(orm.Eq(models.Orders.TotalCents, 0))))).
		// with("orders")
		With(orders).
		// orderByDesc, latest, Users.Age.Desc()
		OrderBy(orm.Desc(u.Age)).
		// skip, take
		Offset(0).Limit(5)
	// doc-example:end guessed-conditions
	return q
}

type results struct {
	users       []models.User
	first, byID value.Optional[models.User]
	one, user   models.User
	count       int64
	exists      bool
	page        orm.PageResult[models.User]
	emails      []string
	total       value.Nullable[decimal.Decimal]
	locked      value.Optional[models.User]
	lockedUser  models.User
}

func reads(ctx context.Context, db database.Executor, tx *database.Tx, q orm.Query[models.User], id model.ID[models.User]) (results, error) {
	// doc-example:begin guessed-reads
	u, o := models.Users, models.Orders
	// get, all, q.Get(ctx, db)
	users, err := orm.All(ctx, db, q)
	// first, q.First(ctx, db); the result is a value.Optional: user, found := first.Get()
	first, err := orm.First(ctx, db, q)
	// firstOrFail
	one, err := orm.Require(ctx, db, q)
	// find, Users.Find; a value.Optional too
	byID, err := orm.Find(ctx, db, u.Table, id)
	// findOrFail
	user, err := orm.RequireKey(ctx, db, u.Table, id)
	// count
	count, err := orm.Count(ctx, db, q)
	// exists
	exists, err := orm.Exists(ctx, db, q)
	// paginate
	page, err := orm.Paginate(ctx, db, q, orm.Page(1, 20))
	// pluck
	emails, err := rows.ReadScalar(rows.SelectScalar(rows.From(q), expr.AsSelected(expr.Row(expr.Value(u.Email))))).All(ctx, db)
	// sum, and likewise expr.Min, expr.Max and expr.Avg
	total, err := rows.ReadScalar(rows.SelectScalar(rows.From(o.Query()), expr.AsSelected(expr.Sum(o.TotalCents)))).RequireFirst(ctx, db)
	// lockForUpdate
	locked, err := orm.FirstLocked(ctx, tx, orm.Lock(q))
	// lockForUpdate()->findOrFail
	lockedUser, err := orm.RequireKeyLocked(ctx, tx, u.Table, id)
	// doc-example:end guessed-reads
	return results{users: users, first: first, byID: byID, one: one, user: user, count: count, exists: exists, page: page, emails: emails, total: total, locked: locked, lockedUser: lockedUser}, err
}

func writes(ctx context.Context, db database.Transactor, email string) (models.User, error) {
	// doc-example:begin guessed-writes
	u := models.Users
	// create, orm.Create
	user, err := orm.Insert(ctx, db, u.Table,
		orm.Set(u.Email, email), orm.Set(u.Age, 29), orm.Set(u.Status, models.StatusActive), orm.Set(u.Level, models.LevelBasic))
	// save, update, orm.Save(ctx, db, &user)
	user, err = orm.Update(ctx, db, u.Query(), u.Key(), user.ID, orm.Set(u.Age, 30))
	// increment
	user, err = orm.Update(ctx, db, u.Query(), u.Key(), user.ID, orm.Increment(u.Age, 1))
	// delete, destroy
	user, err = orm.Delete(ctx, db, u.Query(), u.Key(), user.ID)
	// doc-example:end guessed-writes
	return user, err
}
