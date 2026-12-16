package officequeries_test

import (
	"fmt"
	"foundry.test/consumer/internal/queryfixture"
	"foundry.test/consumer/officequeries"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"slices"
	"testing"
)

func TestLimitedDirectAndThroughRelations(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	e := officequeries.Employees
	limited := officequeries.OfficeLinks.Colleagues.OrderBy(orm.Desc(e.Salary)).Limit(2).With(officequeries.EmployeeLinks.Region)
	counter := &queryfixture.QueryCounter{Executor: f.db}
	q := orm.WithRelationLimits(officequeries.Offices.Query().With(limited), orm.RelationLimits{BatchSize: 1, MaxRows: 100, MaxDepth: 8})
	loaded, err := orm.LoadFrom(ctx, counter, q, []officequeries.Office{f.alpha, f.beta, f.xi})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{{"bob", "cid"}, {"dee"}, {"eve"}} {
		got, ok := loaded[i].Colleagues.Get()
		if !ok || !slices.Equal(names(got), want) {
			t.Fatalf("parent %d: %v", i, names(got))
		}
		for _, child := range got {
			if !child.Region.IsLoaded() {
				t.Fatal("nested relation not loaded")
			}
		}
	}
	before := counter.Queries.Load()
	if _, err := orm.LoadMissingFrom(ctx, counter, q, loaded); err != nil || counter.Queries.Load() != before {
		t.Fatal("missing path reloaded", err)
	}
	regions, err := orm.LoadFrom(ctx, f.db, officequeries.Regions.Query().With(officequeries.RegionLinks.Employees.OrderBy(orm.Desc(e.Salary)).Limit(2)), []officequeries.Region{f.north, f.south})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := regions[0].Employees.Get()
	if !slices.Equal(names(got), []string{"bob", "cid"}) {
		t.Fatal(names(got))
	}
	filtered, err := orm.LoadFrom(ctx, f.db, officequeries.Offices.Query().With(limited.Where(orm.Lt(e.Salary, int64(30)))), []officequeries.Office{f.alpha})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = filtered[0].Colleagues.Get()
	if !slices.Equal(names(got), []string{"ann", "cid"}) {
		t.Fatal("filter applied after limit", names(got))
	}
	visit := func(office officequeries.Office) error {
		children, ok := office.Colleagues.Get()
		if !ok || len(children) > 2 {
			return fmt.Errorf("stream lost relation limit")
		}
		return nil
	}
	streamQuery := officequeries.Offices.Query().With(limited)
	if err := orm.EachChunked(ctx, f.db, streamQuery, 1, visit); err != nil {
		t.Fatal(err)
	}
	if err := orm.Each(ctx, f.db, streamQuery, visit); err != nil {
		t.Fatal(err)
	}
	page, err := orm.Paginate(ctx, f.db, streamQuery, orm.Page(1, 2))
	if err != nil {
		t.Fatal(err)
	}
	for _, office := range page.Items {
		if err := visit(office); err != nil {
			t.Fatal(err)
		}
	}
	// Hiding the intermediate office must remove all its paths before selection.
	if _, err := f.db.Exec(ctx, `UPDATE office_offices SET deleted_at=now() WHERE id=$1`, f.alpha.ID.String()); err != nil {
		t.Fatal(err)
	}
	regions, err = orm.LoadFrom(ctx, f.db, officequeries.Regions.Query().With(officequeries.RegionLinks.Employees.OrderBy(orm.Desc(e.Salary)).Limit(2)), []officequeries.Region{f.north})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = regions[0].Employees.Get()
	if !slices.Equal(names(got), []string{"dee"}) {
		t.Fatal("deleted intermediate counted", names(got))
	}
}
