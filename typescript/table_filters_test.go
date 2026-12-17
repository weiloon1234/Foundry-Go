package typescript

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/datatable"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// A generated client describes named filters as it describes columns, including
// an enum the client has no schema for. A table without them is unchanged.
func TestTableMetadataIncludesNamedFilters(t *testing.T) {
	data, err := os.ReadFile("../tests/fixtures/consumer/clientcontracts/testdata/current-contracts/reporting/contracts_manifest_foundry.gen.json")
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	members := slices.IndexFunc(doc.Tables, func(table manifest.Table) bool { return table.ID == "reports.members" })
	if members < 0 {
		t.Fatal("regression requires the members table")
	}
	table := &doc.Tables[members]
	state := slices.IndexFunc(table.Columns, func(column datatable.ColumnInfo) bool { return column.Name == "state" })
	if state < 0 || table.Columns[state].Filter == nil || len(table.Filters) == 0 {
		t.Fatal("regression requires an enum column filter and a named filter")
	}
	known := *table.Columns[state].Filter
	outside := datatable.FilterInfo{Phase: datatable.WherePhase, Nullable: true, Operators: []datatable.Operator{datatable.Equal},
		Scalar: foundryhttp.URLScalarInfo{Syntax: foundryhttp.EnumURLSyntax, Value: contract.Type{ID: "test.Outside", Kind: contract.IntegerKind, Bits: 64, Cases: []json.RawMessage{[]byte("1"), []byte("9007199254740993")}}}}
	table.Filters = []datatable.NamedFilterInfo{
		table.Filters[0],
		{Name: "anyState", Label: "reports.state", Filter: known},
		{Name: "outside", Label: "reports.outside", Filter: outside},
	}
	if data, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if source, err = manifest.Decode(data); err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(output), "\n    filters: ["); got != 1 {
		t.Fatalf("%d tables describe filters", got)
	}
	runReleaseTypeScript(t, output, `
		const metadata = sdk.tables["reports.members"].metadata ?? sdk.tables["reports.members"];
		const [label, state, outside] = ["orderLabel", "anyState", "outside"].map((name) => metadata.filters.find((filter) => filter.name === name));
		assert.deepEqual([label.name, label.kind, label.operators.includes("icontains")], ["orderLabel", "text", true]);
		assert.equal(state.kind, "enum");
		assert.equal(state.enum, metadata.columns.find((column) => column.name === "state").enum);
		assert.deepEqual({...outside}, {name: "outside", label: "reports.outside", kind: "enum", nullable: true, operators: ["eq"], enum: {cases: ["1", "9007199254740993"]}});
	`)
}
