package recipequeries

import (
	"foundry.test/consumer/models"
	office "foundry.test/consumer/officequeries"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// doc-example:begin ranked-rows
type rankedRow struct {
	ID       model.ID[office.Employee]
	OfficeID model.ID[office.Office]
	Number   int64
}

type rankedRowColumns struct {
	rows.Row[rankedRow]
	ID       rows.Field[rankedRow, model.ID[office.Employee]]
	OfficeID rows.Field[rankedRow, model.ID[office.Office]]
	Number   rows.Field[rankedRow, int64]
}

var rankedRows = rows.Define(func(b rows.Builder[rankedRow], r *rankedRow) rankedRowColumns {
	return rankedRowColumns{Row: b.Row(),
		ID:       rows.IDOf(b, &r.ID),
		OfficeID: rows.IDOf(b, &r.OfficeID),
		Number:   rows.NumberOf(b, &r.Number),
	}
})

// rankedAlias names the derived table of the ranked rows in Go types.
type rankedAlias struct{}

// doc-example:end ranked-rows

type officeCount struct {
	// ID holds the parent key.
	// Example: row.ID
	ID model.ID[office.Office]
	// Count holds the child count.
	// Example: row.Count
	Count int64
}

type officeCountColumns struct {
	rows.Row[officeCount]
	// ID selects the parent key.
	// Example: officeCounts.ID
	ID rows.Field[officeCount, model.ID[office.Office]]
	// Count selects the child count.
	// Example: officeCounts.Count
	Count rows.Field[officeCount, int64]
}

var officeCounts = rows.Define(func(b rows.Builder[officeCount], r *officeCount) officeCountColumns {
	return officeCountColumns{Row: b.Row(),
		ID:    rows.IDOf(b, &r.ID),
		Count: rows.NumberOf(b, &r.Count),
	}
})

type statusCount struct {
	// Status holds the status value.
	// Example: row.Status
	Status models.Status
	// Count holds the user count.
	// Example: row.Count
	Count int64
}

type statusCountColumns struct {
	rows.Row[statusCount]
	// Status selects the status value.
	// Example: statusCounts.Status
	Status rows.Field[statusCount, models.Status]
	// Count selects the user count.
	// Example: statusCounts.Count
	Count rows.Field[statusCount, int64]
}

var statusCounts = rows.Define(func(b rows.Builder[statusCount], r *statusCount) statusCountColumns {
	return statusCountColumns{Row: b.Row(),
		Status: rows.FieldOf(b, &r.Status, orm.Codec(models.StatusCodec())),
		Count:  rows.NumberOf(b, &r.Count),
	}
})

type dayCount struct {
	// Day holds the calendar day in the application's time zone.
	// Example: row.Day
	Day temporal.Date
	// Count holds the rows of that day.
	// Example: row.Count
	Count int64
}

type dayCountColumns struct {
	rows.Row[dayCount]
	// Day selects the calendar day.
	// Example: dayCounts.Day
	Day rows.Field[dayCount, temporal.Date]
	// Count selects the rows of that day.
	// Example: dayCounts.Count
	Count rows.Field[dayCount, int64]
}

var dayCounts = rows.Define(func(b rows.Builder[dayCount], r *dayCount) dayCountColumns {
	return dayCountColumns{Row: b.Row(),
		Day:   rows.TimeOf(b, &r.Day),
		Count: rows.NumberOf(b, &r.Count),
	}
})
