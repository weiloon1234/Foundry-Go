package recipequeries

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"foundry.test/consumer/internal/queryfixture"
	"foundry.test/consumer/models"
	office "foundry.test/consumer/officequeries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// TestPostgresQueryRecipes checks the guide queries against isolated fixture data.
// Example: go test -run TestPostgresQueryRecipes ./recipequeries
func TestPostgresQueryRecipes(t *testing.T) {
	queryfixture.Run(t, func(tx *database.Tx, _ []models.User) error {
		ctx := t.Context()
		for _, sql := range []string{
			`CREATE TABLE office_offices(id uuid PRIMARY KEY, code text NOT NULL, region_id uuid NOT NULL, name text NOT NULL, deleted_at timestamptz)`,
			`CREATE TABLE office_employees(id uuid PRIMARY KEY, office_id uuid NOT NULL REFERENCES office_offices(id), name text NOT NULL, salary bigint NOT NULL, hired_at timestamptz NOT NULL)`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		var parents []office.Office
		region, err := model.ParseID[office.Region]("10000000-0000-0000-0000-000000000001")
		if err != nil {
			return err
		}
		for i := 1; i <= 4; i++ {
			id, err := model.ParseID[office.Office](fmt.Sprintf("20000000-0000-0000-0000-%012d", i))
			if err != nil {
				return err
			}
			parent, err := orm.Insert(ctx, tx, office.Offices.Table, orm.Set(office.Offices.ID, id), orm.Set(office.Offices.Code, fmt.Sprint(i)), orm.Set(office.Offices.RegionID, region), orm.Set(office.Offices.Name, fmt.Sprint(i)))
			if err != nil {
				return err
			}
			parents = append(parents, parent)
		}
		var employees []office.Employee
		// First parent has three children, second one, third none, fourth one.
		// The first two hires tie; ascending ID chooses the first deterministically.
		for i, parent := range []int{0, 0, 0, 1, 3} {
			id, err := model.ParseID[office.Employee](fmt.Sprintf("30000000-0000-0000-0000-%012d", i+1))
			if err != nil {
				return err
			}
			hired := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			if i == 2 {
				hired = hired.Add(-24 * time.Hour)
			}
			salary := int64(20)
			if i == 4 {
				salary = 5
			}
			employee, err := orm.Insert(ctx, tx, office.Employees.Table, orm.Set(office.Employees.ID, id), orm.Set(office.Employees.OfficeID, parents[parent].ID), orm.Set(office.Employees.Name, fmt.Sprint(i)), orm.Set(office.Employees.Salary, salary), orm.Set(office.Employees.HiredAt, hired))
			if err != nil {
				return err
			}
			employees = append(employees, employee)
		}
		limited := office.OfficeLinks.Colleagues.OrderBy(orm.Desc(office.Employees.HiredAt), orm.Asc(office.Employees.ID)).Limit(2)
		latest := office.OfficeLinks.Newest.OrderBy(orm.Desc(office.Employees.HiredAt))
		page, err := orm.Paginate(ctx, tx, office.Offices.Query().OrderBy(orm.Asc(office.Offices.ID)).With(limited, latest), orm.Page(1, 4))
		if err != nil {
			return err
		}
		if len(page.Items) != 4 {
			t.Fatal("parent page lost rows")
		}
		for i, parent := range page.Items {
			children, loaded := parent.Colleagues.Get()
			if !loaded || len(children) != []int{2, 1, 0, 1}[i] {
				t.Fatal("per-parent limit", i, children)
			}
			one, loaded := parent.Newest.Get()
			if !loaded || one.IsSet() != (i != 2) {
				t.Fatal("latest singular slot", i)
			}
			if i == 0 {
				if children[0].ID != employees[0].ID || children[1].ID != employees[1].ID {
					t.Fatal("limit tie ordering")
				}
				chosen, _ := one.Get()
				if chosen.ID != employees[1].ID {
					t.Fatal("LatestOfMany breaks timestamp ties by descending key")
				}
			}
		}
		top, err := newestRows(ctx, tx, 2)
		if err != nil {
			return err
		}
		if len(top) != 4 || top[0].ID != employees[0].ID || top[1].ID != employees[1].ID || top[2].Number != 1 || top[3].Number != 1 {
			t.Fatal("ranked report", top)
		}
		one, err := newestOne(ctx, tx)
		if err != nil {
			return err
		}
		if len(one) != 3 || one[0].ID != employees[0].ID || one[1].ID != employees[3].ID || one[2].ID != employees[4].ID {
			t.Fatal("distinct selection", one)
		}
		counted, matching, err := parentCounts(ctx, tx)
		if err != nil {
			return err
		}
		want := map[model.ID[office.Office]]int64{parents[0].ID: 3, parents[1].ID: 1, parents[2].ID: 0, parents[3].ID: 1}
		if matching != 2 || len(counted) != 4 {
			t.Fatal("EXISTS multiplied parents or aggregate lost empty parent")
		}
		for _, parent := range counted {
			n, ok := parent.Headcount.Get()
			if !ok || n != want[parent.ID] {
				t.Fatal("relation count", parent.ID)
			}
		}
		projected, err := projectedCounts(ctx, tx)
		if err != nil {
			return err
		}
		got := make(map[model.ID[office.Office]]int64)
		for _, item := range projected {
			got[item.ID] = item.Count
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatal("grouped left join", got)
		}
		statuses, err := groupedCounts(ctx, tx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(statuses, map[models.Status]int64{models.StatusActive: 3, models.StatusDisabled: 0}) {
			t.Fatal("zero enum count", statuses)
		}
		// Four of the five were hired at midnight UTC on 2 January, which is the evening of
		// 1 January in New York, and the fifth a day earlier.
		for _, zone := range []struct {
			name temporal.ZoneName
			want []int64
		}{{temporal.UTC, []int64{0, 1, 4, 0}}, {"America/New_York", []int64{1, 4, 0, 0}}} {
			dates, err := temporal.NewService(testkit.NewClock(time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)), zone.name)
			if err != nil {
				return err
			}
			days, err := hiresPerDay(ctx, tx, dates, 4)
			if err != nil {
				return err
			}
			for i, day := range days {
				if want := fmt.Sprintf("2026-01-%02d", i); i > 0 && day.Day.String() != want || day.Count != zone.want[i] {
					t.Fatal("rows per day", zone.name, i, day)
				}
			}
		}
		if _, err := orm.Delete(ctx, tx, office.Offices.Query(), office.Offices.ID, parents[3].ID); err != nil {
			return err
		}
		counter := &queryfixture.QueryCounter{Executor: tx}
		indexed, err := batchLookup(ctx, counter, employees)
		if err != nil {
			return err
		}
		if counter.Queries.Load() != 1 || len(indexed) != 2 {
			t.Fatal("batch lookup did not use one read")
		}
		if _, ok := indexed[parents[3].ID]; ok {
			t.Fatal("missing key exposed hidden parent")
		}
		for _, id := range []model.ID[office.Office]{parents[0].ID, parents[1].ID} {
			if indexed[id].ID != id {
				t.Fatal("batch lookup key mismatch")
			}
		}
		withDeleted, err := batchLookupWithDeleted(ctx, tx, []model.ID[office.Office]{parents[0].ID, parents[3].ID})
		if err != nil {
			return err
		}
		if len(withDeleted) != 2 || withDeleted[parents[3].ID].ID != parents[3].ID {
			t.Fatal("deleted parent missing from the lookup of a query with deleted rows", withDeleted)
		}
		counter.Queries.Store(0)
		counts, err := countPayroll(ctx, counter)
		if err != nil {
			return err
		}
		if counter.Queries.Load() != 1 || counts != (payroll{Employees: 5, WellPaid: 4}) {
			t.Fatal("several counts of one table", counts, counter.Queries.Load())
		}
		counter.Queries.Store(0)
		paid, err := countPaidAtLeast(ctx, counter, []int64{0, 5, 6, 21})
		if err != nil {
			return err
		}
		if counter.Queries.Load() != 1 || !reflect.DeepEqual(paid, []int64{5, 5, 4, 0}) {
			t.Fatal("counts from a list", paid, counter.Queries.Load())
		}
		historical, err := history(ctx, tx)
		if err != nil {
			return err
		}
		if len(historical) != 5 {
			t.Fatal("history lost deleted parent's child")
		}
		e, o := office.Employees, office.Offices
		child := rows.As[employeeAlias](e.Query(), "employee")
		parent := rows.As[officeAlias](o.Query(), "parent")
		on := rows.On(expr.At(rows.Scope(child), e.OfficeID), expr.At(rows.Scope(parent), o.ID))
		inner := rows.InnerJoin(child, parent, on)
		if n, err := rows.ReadRecord(rows.SelectRecord(inner, rows.LeftScope(inner, rows.Scope(child)))).Count(ctx, tx); err != nil || n != 4 {
			t.Fatal("hidden inner join", n, err)
		}
		left := rows.LeftJoin(child, parent, on)
		missing := expr.AtNullable(rows.NullableRightScope(left, rows.Scope(parent)), o.ID)
		absent, err := rows.ReadRecord(rows.SelectRecord(left, rows.LeftScope(left, rows.Scope(child))).Where(expr.IsNull(missing))).All(ctx, tx)
		if err != nil {
			return err
		}
		if len(absent) != 1 || absent[0].ID != employees[4].ID {
			t.Fatal("left join did not preserve history with empty parent")
		}
		return nil
	})
}
