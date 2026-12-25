// Package recipequeries demonstrates common typed query shapes.
package recipequeries

import (
	"context"
	"time"

	"foundry.test/consumer/models"
	office "foundry.test/consumer/officequeries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

type employeeAlias struct{}
type officeAlias struct{}
type countAlias struct{}
type countJoin = rows.Left[rows.Alias[officeAlias, office.Office], rows.Alias[countAlias, officeCount]]

func newestRows(ctx context.Context, db database.Executor, n int64) ([]rankedRow, error) {
	// doc-example:begin recipe-newest-per-group-rows
	e := office.Employees
	source := e.Query()
	window := expr.WindowFor(rows.ModelScope(source)).
		PartitionBy(expr.Group(expr.Value(e.OfficeID))).
		OrderBy(expr.Desc(expr.Value(e.HiredAt)), expr.Asc(expr.Value(e.ID)))
	ranked := rows.Select(rows.From(source), rankedRows,
		rows.Map(rankedRows.ID, expr.Value(e.ID)),
		rows.Map(rankedRows.OfficeID, expr.Value(e.OfficeID)),
		rows.MapSelected(rankedRows.Number, expr.RowNumber(window)))
	derived := rows.AsRecord[rankedAlias](rows.RecordOf(ranked), "ranked")
	scope := rows.Scope(derived)
	top := rows.SelectRecord(derived, scope).
		Where(expr.LessOrEqual(rows.At(scope, rankedRows.Number), expr.ParamOf(rows.At(scope, rankedRows.Number), n))).
		OrderBy(expr.Asc(rows.At(scope, rankedRows.OfficeID)), expr.Asc(rows.At(scope, rankedRows.Number)))
	return rows.ReadRecord(top).All(ctx, db)
	// doc-example:end recipe-newest-per-group-rows
}

func newestOne(ctx context.Context, db database.Executor) ([]office.Employee, error) {
	// doc-example:begin recipe-newest-one-per-group
	e := office.Employees
	query := rows.OrderBy(
		rows.DistinctOn(rows.FromModel(e.Query()), expr.Group(expr.Value(e.OfficeID))),
		expr.Asc(expr.Value(e.OfficeID)), expr.Desc(expr.Value(e.HiredAt)), expr.Asc(expr.Value(e.ID)))
	return rows.Read(query).All(ctx, db)
	// doc-example:end recipe-newest-one-per-group
}

// doc-example:begin recipe-count-per-parent
func parentCounts(ctx context.Context, db database.Executor) ([]office.Office, int64, error) {
	parents, err := orm.All(ctx, db, office.Offices.Query().With(office.OfficeValues.Headcount))
	if err != nil {
		return nil, 0, err
	}
	matching, err := orm.Count(ctx, db, office.Offices.Query().Where(
		orm.Has(office.OfficeLinks.Colleagues.Where(orm.Gt(office.Employees.Salary, int64(10))))))
	return parents, matching, err
}

func projectedCounts(ctx context.Context, db database.Executor) ([]officeCount, error) {
	e, o := office.Employees, office.Offices
	grouped := rows.GroupBy(rows.Select(rows.From(e.Query()), officeCounts,
		rows.Map(officeCounts.ID, expr.Value(e.OfficeID)),
		rows.MapSelected(officeCounts.Count, expr.AsSelected(expr.Count[office.Employee]()))),
		expr.Group(expr.Value(e.OfficeID)))
	counts := rows.AsRecord[countAlias](rows.RecordOf(grouped), "counts")
	parents := rows.As[officeAlias](o.Query(), "parent")
	joined := rows.LeftJoin(parents, counts,
		rows.OnEqual(expr.At(rows.Scope(parents), o.ID), rows.At(rows.Scope(counts), officeCounts.ID)))
	parentScope := rows.LeftScope(joined, rows.Scope(parents))
	countScope := rows.NullableRightScope(joined, rows.Scope(counts))
	query := rows.Select(joined, officeCounts,
		rows.Map(officeCounts.ID, expr.At(parentScope, o.ID)),
		rows.MapSelected(officeCounts.Count, expr.AsSelected(expr.Coalesce(rows.AtNullable(countScope, officeCounts.Count), expr.Constant[countJoin](codec.Signed[int64](), 0)))))
	return rows.Read(query).All(ctx, db)
}

// doc-example:end recipe-count-per-parent

func batchLookup(ctx context.Context, db database.Executor, employees []office.Employee) (map[model.ID[office.Office]]office.Office, error) {
	// doc-example:begin recipe-batch-lookup
	ids := make([]model.ID[office.Office], 0, len(employees))
	for _, employee := range employees {
		ids = append(ids, employee.OfficeID)
	}
	// The caller checks parent, ok := offices[employee.OfficeID] and decides how to handle absence.
	return orm.FindMany(ctx, db, office.Offices.Table, ids)
	// doc-example:end recipe-batch-lookup
}

func batchLookupWithDeleted(ctx context.Context, db database.Executor, ids []model.ID[office.Office]) (map[model.ID[office.Office]]office.Office, error) {
	// doc-example:begin recipe-batch-lookup-query
	offices := office.Offices
	return orm.FindManyFrom(ctx, db, offices.Query().WithTrashed(), offices.Key(), ids)
	// doc-example:end recipe-batch-lookup-query
}

type payroll struct{ Employees, Unpaid, WellPaid int64 }

func countPayroll(ctx context.Context, db database.Executor) (payroll, error) {
	// doc-example:begin recipe-several-counts
	var counts payroll
	salary := office.Employees.Salary
	total, err := rows.CountEach(ctx, db, office.Employees.Query(),
		rows.CountWhere(&counts.Unpaid, expr.ModelPredicate(orm.Eq(salary, 0))),
		rows.CountWhere(&counts.WellPaid, expr.ModelPredicate(orm.Gte(salary, 20))))
	counts.Employees = total
	return counts, err
	// doc-example:end recipe-several-counts
}

// doc-example:begin recipe-counts-in-a-loop
// countPaidAtLeast returns, for each amount, how many employees are paid that much or more.
func countPaidAtLeast(ctx context.Context, db database.Executor, amounts []int64) ([]int64, error) {
	counts := make([]int64, len(amounts))
	counters := make([]rows.Counter[office.Employee], len(amounts))
	for i, amount := range amounts {
		counters[i] = rows.CountWhere(&counts[i], expr.ModelPredicate(orm.Gte(office.Employees.Salary, amount)))
	}
	_, err := rows.CountEach(ctx, db, office.Employees.Query(), counters...)
	return counts, err
}

// doc-example:end recipe-counts-in-a-loop

func groupedCounts(ctx context.Context, db database.Executor) (map[models.Status]int64, error) {
	// doc-example:begin recipe-grouped-counts
	u := models.Users
	query := rows.GroupBy(rows.Select(rows.From(u.Query()), statusCounts,
		rows.Map(statusCounts.Status, expr.Value(u.Status)),
		rows.MapSelected(statusCounts.Count, expr.AsSelected(expr.Count[models.User]()))),
		expr.Group(expr.Value(u.Status)))
	counts, err := rows.Read(query).All(ctx, db)
	if err != nil {
		return nil, err
	}
	result := make(map[models.Status]int64)
	for _, status := range models.StatusValues() {
		result[status] = 0
	}
	for _, count := range counts {
		result[count.Status] = count.Count
	}
	return result, nil
	// doc-example:end recipe-grouped-counts
}

func history(ctx context.Context, db database.Executor) ([]office.Employee, error) {
	// doc-example:begin recipe-history-of-deleted
	e, o := office.Employees, office.Offices
	employees := rows.As[employeeAlias](e.Query(), "employee")
	parents := rows.As[officeAlias](o.Query().WithTrashed(), "parent")
	joined := rows.InnerJoin(employees, parents,
		rows.On(expr.At(rows.Scope(employees), e.OfficeID), expr.At(rows.Scope(parents), o.ID)))
	query := rows.SelectRecord(joined, rows.LeftScope(joined, rows.Scope(employees)))
	return rows.ReadRecord(query).All(ctx, db)
	// doc-example:end recipe-history-of-deleted
}

func hiresPerDay(ctx context.Context, db database.Executor, dates temporal.Service, count int) ([]dayCount, error) {
	// doc-example:begin recipe-rows-per-day
	today, err := dates.Today()
	if err != nil {
		return nil, err
	}
	first, err := today.AddDays(1 - count)
	if err != nil {
		return nil, err
	}
	zone, err := expr.LoadTimeZone(string(dates.TimeZone()))
	if err != nil {
		return nil, err
	}
	e := office.Employees
	start := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, dates.Location())
	day := expr.DateOf(expr.LocalAt(expr.Value(e.HiredAt), zone))
	query := rows.GroupBy(rows.Select(rows.From(e.Query().Where(orm.Gte(e.HiredAt, start))), dayCounts,
		rows.MapSelected(dayCounts.Day, expr.AsSelected(day)),
		rows.MapSelected(dayCounts.Count, expr.AsSelected(expr.Count[office.Employee]()))),
		expr.Group(day))
	stored, err := rows.Read(query).All(ctx, db)
	if err != nil {
		return nil, err
	}
	counts := make(map[temporal.Date]int64, len(stored))
	for _, row := range stored {
		counts[row.Day] = row.Count
	}
	days := make([]dayCount, count)
	for i := range days {
		date, err := first.AddDays(i)
		if err != nil {
			return nil, err
		}
		days[i] = dayCount{Day: date, Count: counts[date]}
	}
	return days, nil
	// doc-example:end recipe-rows-per-day
}
