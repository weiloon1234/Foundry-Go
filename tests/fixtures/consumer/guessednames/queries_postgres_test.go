package guessednames

import (
	"testing"

	"foundry.test/consumer/internal/queryfixture"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

// TestPostgresGuessedConditions stores one user that breaks each condition and two
// that meet them all, so a condition that means something else changes the result.
func TestPostgresGuessedConditions(t *testing.T) {
	queryfixture.Run(t, func(tx *database.Tx, _ []models.User) error {
		ctx, u, o := t.Context(), models.Users, models.Orders
		const email = "guess@example.test"
		store := func(cents []int64, changes ...orm.Assignment[models.User]) models.User {
			t.Helper()
			user, err := orm.Insert(ctx, tx, u.Table,
				orm.Set(u.Email, email), orm.Set(u.Age, 45), orm.Set(u.Status, models.StatusActive), orm.Set(u.Level, models.LevelBasic))
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) > 0 {
				if user, err = orm.Update(ctx, tx, u.Query(), u.Key(), user.ID, changes...); err != nil {
					t.Fatal(err)
				}
			}
			for _, amount := range cents {
				if _, err := orm.Insert(ctx, tx, o.Table, orm.Set(o.BuyerID, user.ID), orm.Set(o.TotalCents, amount)); err != nil {
					t.Fatal(err)
				}
			}
			return user
		}
		enough := []int64{100}
		advanced := store(enough, orm.Set(u.Age, 30), orm.Set(u.Level, models.LevelAdvanced))
		older := store(enough)
		store(enough, orm.Set(u.Email, "other@example.test"))
		store(enough, orm.Set(u.Status, models.StatusDisabled))
		store(enough, orm.Set(u.Age, 70))
		store(enough, orm.Set(u.Nickname, "Bee"))
		store(enough, orm.Set(u.Age, 30))
		store([]int64{99})
		store([]int64{100, 0})

		found, err := orm.All(ctx, tx, conditions(email, []models.Status{models.StatusActive}))
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 2 || found[0].ID != older.ID || found[1].ID != advanced.ID {
			t.Fatalf("%d users instead of the older one and then the advanced one", len(found))
		}
		if orders, loaded := found[0].Orders.Get(); !loaded || len(orders) != 1 {
			t.Fatal("orders of the first user", loaded, len(orders))
		}
		return nil
	})
}

// TestPostgresGuessedNames runs the reads and writes of the guide: a call that compiles
// but fails, or returns something else than the guessed name promises, fails here.
func TestPostgresGuessedNames(t *testing.T) {
	queryfixture.Run(t, func(tx *database.Tx, users []models.User) error {
		ctx := t.Context()
		got, err := reads(ctx, tx, tx, models.Users.Query().OrderBy(orm.Asc(models.Users.Email)), users[0].ID)
		if err != nil {
			t.Fatal("reads", err)
		}
		total, present := got.total.Get()
		if len(got.users) != 3 || !got.first.IsSet() || !got.byID.IsSet() || got.one.ID != got.users[0].ID || got.user.ID != users[0].ID ||
			got.count != 3 || !got.exists || got.page.Total != 3 || len(got.emails) != 3 || !present || total.IsZero() || !got.locked.IsSet() {
			t.Fatalf("reads: %d users, count %d, page of %d, %d emails, total %s", len(got.users), got.count, got.page.Total, len(got.emails), total)
		}
		written, err := writes(ctx, tx, "guess@example.test")
		if err != nil || written.Age != 31 {
			t.Fatal("writes", written.Age, err)
		}
		if left, err := orm.Count(ctx, tx, models.Users.Query()); err != nil || left != 3 {
			t.Fatal("the deleted user is still there", left, err)
		}
		return nil
	})
}
