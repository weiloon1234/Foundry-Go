package recipequeries

import (
	"foundry.test/consumer/models"
	office "foundry.test/consumer/officequeries"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/model"
)

type rankedRow struct {
	// ID holds the employee key.
	// Example: row.ID
	ID model.ID[office.Employee]
	// OfficeID holds the group key.
	// Example: row.OfficeID
	OfficeID model.ID[office.Office]
	// Number holds the position within the group.
	// Example: row.Number
	Number int64
}

type rankedRowColumns struct {
	rows.Row[rankedRow]
	// ID selects the employee key.
	// Example: rankedRows.ID
	ID rows.Field[rankedRow, model.ID[office.Employee]]
	// OfficeID selects the group key.
	// Example: rankedRows.OfficeID
	OfficeID rows.Field[rankedRow, model.ID[office.Office]]
	// Number selects the position within the group.
	// Example: rankedRows.Number
	Number rows.Field[rankedRow, int64]
}

var rankedRows = rows.Define(func(b rows.Builder[rankedRow], r *rankedRow) rankedRowColumns {
	return rankedRowColumns{Row: b.Row(),
		ID:       rows.IDOf(b, &r.ID),
		OfficeID: rows.IDOf(b, &r.OfficeID),
		Number:   rows.NumberOf(b, &r.Number),
	}
})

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
