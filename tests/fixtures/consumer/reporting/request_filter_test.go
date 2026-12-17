package reporting

import (
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/datatable"
)

func TestRequestRuleTableDescriptionAndCompile(t *testing.T) {
	calls := 0
	table := membersByRule(func(Member, time.Time) bool { calls++; return true })
	if err := table.Validate(); err != nil {
		t.Fatal(err)
	}
	info, err := table.Description()
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Filters) != 2 || info.Filters[1].Name != "matchesRule" {
		t.Fatalf("filters: %+v", info.Filters)
	}
	_, err = datatable.Compile(t.Context(), table, datatable.DefaultConfig(), Authority{}, datatable.Request{
		Filters: []datatable.Filter{{Column: "matchesRule", Op: datatable.Equal, Values: []string{"true"}}},
	})
	if err == nil || !strings.Contains(err.Error(), "matchesRule") || calls != 0 {
		t.Fatalf("compile: calls=%d err=%v", calls, err)
	}
}
