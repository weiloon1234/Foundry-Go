package softqueries_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"foundry.test/consumer/softqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/testkit/factory"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestPostgresFindManyAllWithinSetNullableAndOverride(t *testing.T) {
	runSoft(t, func(tx *database.Tx, _ *testkit.Clock) error {
		ctx := t.Context()
		f := softqueries.Members
		members, err := factory.Define(f.Table, func(_ context.Context, n factory.Sequence) ([]orm.Assignment[softqueries.Member], error) {
			return []orm.Assignment[softqueries.Member]{orm.Set(f.Name, fmt.Sprintf("member-%d", n))}, nil
		})
		if err != nil {
			return err
		}
		parent, err := members.CreateWith(ctx, tx, factory.Override(orm.Set(f.Name, "  PARENT ")))
		if err != nil {
			return err
		}
		if parent.Name != "parent" {
			return errors.New("override lost the replaced value or its mutator")
		}
		if _, err := members.CreateWith(ctx, tx, factory.Override(orm.Set(f.Name, "a"), orm.Set(f.Name, "b"))); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "soft_members.name") {
			return fmt.Errorf("repeated override: %v", err)
		}
		child, err := members.CreateWith(ctx, tx, factory.Override(orm.SetNullable(f.ParentID, value.Of(parent.ID))))
		if err != nil {
			return err
		}
		if got, present := child.ParentID.Get(); !present || got != parent.ID {
			return errors.New("SetNullable lost its value")
		}
		child, err = orm.Update(ctx, tx, f.Query(), f.Key(), child.ID, orm.SetNullable(f.ParentID, value.Null[model.ID[softqueries.Member]]()))
		if err != nil {
			return err
		}
		if !child.ParentID.IsNull() {
			return errors.New("SetNullable did not write NULL")
		}
		deleted, err := members.Create(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := orm.Delete(ctx, tx, f.Query(), f.Key(), deleted.ID); err != nil {
			return err
		}
		missing, err := model.NewIDAt[softqueries.Member](time.Now())
		if err != nil {
			return err
		}
		found, err := orm.FindMany(ctx, tx, f.Table, []model.ID[softqueries.Member]{parent.ID, child.ID, parent.ID, deleted.ID, missing})
		if err != nil {
			return err
		}
		if len(found) != 2 || found[parent.ID].Name != "parent" || found[child.ID].ID != child.ID {
			return fmt.Errorf("FindMany returned %d row(s)", len(found))
		}
		if all, err := orm.AllWithin(ctx, tx, f.Query(), 2); err != nil || len(all) != 2 {
			return fmt.Errorf("AllWithin at the maximum: %d, %v", len(all), err)
		}
		if all, err := orm.AllWithin(ctx, tx, f.Query(), 1); !errors.Is(err, orm.ErrRowLimit) || all != nil {
			return fmt.Errorf("AllWithin over the maximum: %d, %v", len(all), err)
		}
		return nil
	})
}
