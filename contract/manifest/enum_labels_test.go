package manifest

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/enum"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type Choice string

const choiceOwner = "github.com/weiloon1234/Foundry-Go/contract/manifest"

// choiceEnum has the cases Second and First, in this order, with the label keys prefix.second and prefix.first.
func choiceEnum(name, prefix string) enum.Descriptor[Choice] {
	second, first := enum.Case[Choice]{Name: "Second", Value: "b"}, enum.Case[Choice]{Name: "First", Value: "a"}
	if prefix != "" {
		second.LabelKey, first.LabelKey = i18n.MessageKey(prefix+".second"), i18n.MessageKey(prefix+".first")
	}
	return enum.Describe(choiceOwner, name, second, first)
}

func (Choice) EnumDescriptor() enum.Descriptor[Choice] { return choiceEnum("Choice", "choice") }
func (c Choice) MarshalText() ([]byte, error)          { return []byte(c), nil }
func (c *Choice) UnmarshalText(text []byte) error      { *c = Choice(text); return nil }

type StateDTO struct {
	Plain Choice `json:"plain"`
	State Choice `json:"state"`
}
type ChoiceRow struct {
	ID    int64  `json:"id"`
	State Choice `json:"state"`
}
type sortQuery struct{ Sort Choice }

type choiceRecord struct {
	ID     int64
	Choice Choice
}
type choiceColumns struct {
	orm.Table[choiceRecord, int64]
	ID     orm.Primary[choiceRecord, int64]
	Choice orm.Enum[choiceRecord, Choice]
}

// choiceSources has the table route "admin.choices", with State in a column and Choice in a filter beside the
// columns, the route "admin.sorted" with Sort in its query, and the route "web.state", which returns State and
// Plain. Plain has no labels.
func choiceSources(t *testing.T, messages ...i18n.MessageKey) Sources {
	t.Helper()
	models := orm.Define("choices", func(b orm.Builder[choiceRecord], r *choiceRecord) choiceColumns {
		table := orm.TableOf(b, &r.ID)
		return choiceColumns{table, orm.PrimaryOf(b, table.Key()), orm.EnumOf(b, &r.Choice)}
	})
	integer := contract.Type{ID: "int64", Kind: contract.IntegerKind, Bits: 64, Signed: true}
	object := func(name string, properties ...contract.Property) contract.Type {
		return contract.Type{ID: contract.TypeID(choiceOwner + "." + name), Kind: contract.ObjectKind, Properties: properties}
	}
	state, plain := contract.EnumType(choiceOwner+".State", choiceEnum("State", "state")), contract.EnumType(choiceOwner+".Plain", choiceEnum("Plain", ""))
	rowType := object("ChoiceRow", contract.Property{Name: "id", Type: integer.ID, Required: true}, contract.Property{Name: "state", Type: state.ID, Required: true})
	id := expr.AsSelected(expr.OrderRow(expr.Value(models.ID)))
	table := datatable.Define(datatable.Spec[choiceRecord, ChoiceRow, struct{}]{ID: "choices",
		Row: contract.DefineJSON[ChoiceRow](contract.Schema{Root: rowType.ID, Types: []contract.Type{rowType, integer, state}}),
		Columns: []datatable.ColumnRegistration[choiceRecord, ChoiceRow]{
			datatable.Column(validation.DefineBinding("id", func(r *ChoiceRow) *int64 { return &r.ID }), "rows.id", id),
			datatable.Column(validation.DefineBinding("state", func(r *ChoiceRow) *Choice { return &r.State }), "rows.id", expr.AsSelected(expr.CompareRow(expr.Value(models.Choice)))),
		},
		Filters: []datatable.FilterRegistration[choiceRecord]{
			datatable.DefineFilter("choice", "rows.id", datatable.Where(foundryhttp.EnumQuery[Choice, *Choice](Choice("").EnumDescriptor()), expr.CompareFilter(expr.CompareRow(expr.Value(models.Choice))))),
		},
		Stable:    []expr.ProjectionOrder[choiceRecord]{expr.AscValue(id)},
		Authorize: func(context.Context, struct{}, datatable.Action) error { return nil },
		Source: func(context.Context, struct{}) (rows.SelectionSource[choiceRecord], error) {
			return rows.From(models.Query()), nil
		},
	})
	tables, err := datatable.NewRegistry(table.Registration())
	if err != nil {
		t.Fatal(err)
	}

	stateType := object("StateDTO", contract.Property{Name: "plain", Type: plain.ID, Required: true}, contract.Property{Name: "state", Type: state.ID, Required: true})
	route := func(id foundryhttp.RouteID, method foundryhttp.Method) foundryhttp.RouteSpec {
		return foundryhttp.RouteSpec{ID: id, Method: method, Access: foundryhttp.Public}
	}
	query := datatable.QueryEndpoint(table, foundryhttp.DefineRoute(route("admin.choices", foundryhttp.POST), foundryhttp.StaticPath("/choices")), foundryhttp.EmptyQuery())
	sorted := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(route("admin.sorted", foundryhttp.GET), foundryhttp.StaticPath("/sorted")),
		foundryhttp.DefineQuery(foundryhttp.QueryParam("sort", foundryhttp.EnumQuery[Choice, *Choice](choiceEnum("Sort", "sort")), func(query *sortQuery) *Choice { return &query.Sort })), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, contract.StringJSON[string]()))
	shown := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(route("web.state", foundryhttp.GET), foundryhttp.StaticPath("/state")),
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, contract.DefineJSON[StateDTO](contract.Schema{Root: stateType.ID, Types: []contract.Type{stateType, state, plain}})))
	router, err := foundryhttp.NewRouter(query.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, datatable.Request]) (pagination.NumberedResponse[ChoiceRow], error) {
		panic("metadata invoked handler")
	}), sorted.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, sortQuery, foundryhttp.NoBody]) (string, error) {
		panic("metadata invoked handler")
	}), shown.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (StateDTO, error) {
		panic("metadata invoked handler")
	}))
	if err != nil {
		t.Fatal(err)
	}

	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	texts := make(map[i18n.MessageKey]i18n.Template)
	var definitions []i18n.MessageDefinition
	for _, key := range messages {
		texts[key] = i18n.Template{Text: string(key)}
		definitions = append(definitions, i18n.MessageDefinition{Key: key})
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, definitions, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": texts})
	if err != nil {
		t.Fatal(err)
	}
	return Sources{HTTP: router, Tables: tables, Catalog: catalog}
}

var choiceMessages = []i18n.MessageKey{"rows.id", "choice.first", "choice.second", "sort.first", "sort.second", "state.first", "state.second", "unused.first", "unused.second"}

func enumNames(definitions []enum.Definition) string {
	var names []string
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return strings.Join(names, " ")
}

func TestBuildAddsTheLabelsOfUsedEnums(t *testing.T) {
	definition := func(name, prefix string) enum.Definition {
		result, err := choiceEnum(name, prefix).Definition()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	sources := choiceSources(t, choiceMessages...)
	// State is used too: listing it is allowed and adds nothing. Nothing uses Unused.
	sources.Enums = []enum.Definition{definition("Unused", "unused"), definition("State", "state")}
	source, err := Build(t.Context(), sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources.Enums) != 2 || sources.Enums[0].Name != "Unused" {
		t.Fatal("Build changed the caller's list", sources.Enums)
	}
	document, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got := enumNames(document.Enums); got != "Choice Sort State Unused" {
		t.Fatalf("enums = %s", got)
	}
	want, err := json.Marshal(definition("Sort", "sort"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(document.Enums[1]); err != nil || string(got) != string(want) {
		t.Fatalf("added enum = %s, want %s, %v", got, want, err)
	}
	// The browser client finds the labels of a filter's enum by its type.
	if !slices.ContainsFunc(document.Types, func(typ contract.Type) bool { return typ.ID == choiceOwner+".Choice" }) {
		t.Fatal("the enum of the filter is no exported type")
	}

	for route, want := range map[foundryhttp.RouteID]string{"admin": "Choice Sort State Unused", "admin.sorted": "Sort Unused", "web": "State Unused"} {
		projected, err := source.Project(Selection{Routes: []foundryhttp.RouteID{route}})
		if err != nil {
			t.Fatal(err)
		}
		document, err := projected.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if got := enumNames(document.Enums); got != want {
			t.Errorf("projection %s has the enums %q, want %q", route, got, want)
		}
	}

	// An application without messages has no text for a label. It keeps its contracts, without labels.
	source, err = Build(t.Context(), Sources{Schemas: []contract.Schema{{Root: choiceOwner + ".State", Types: []contract.Type{contract.EnumType(choiceOwner+".State", choiceEnum("State", "state"))}}}})
	if err == nil {
		document, err = source.Snapshot()
	}
	if err != nil || len(document.Enums) != 0 {
		t.Fatalf("enums without a catalogue = %s, %v", enumNames(document.Enums), err)
	}
}

func TestBuildRefusesDifferentLabelsOfOneEnum(t *testing.T) {
	schema := func(prefix string) contract.Schema {
		return contract.Schema{Root: choiceOwner + ".Choice", Types: []contract.Type{contract.EnumType(choiceOwner+".Choice", choiceEnum("Choice", prefix))}}
	}
	sources := choiceSources(t, choiceMessages...)
	sources.Schemas = []contract.Schema{schema("choice"), schema("")}
	if _, err := Build(t.Context(), sources); err != nil {
		t.Fatal("the same labels, and a definition without labels, are refused:", err)
	}
	sources.Schemas = append(sources.Schemas, schema("sort"))
	want := "enum " + choiceOwner + ".Choice has definitions with different names or labels"
	if built, err := Build(t.Context(), sources); built != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("two sets of labels: %v, want %s", err, want)
	}
	listed, err := choiceEnum("Choice", "sort").Definition()
	if err != nil {
		t.Fatal(err)
	}
	sources.Enums = []enum.Definition{listed}
	built, err := Build(t.Context(), sources)
	if err != nil {
		t.Fatal(err)
	}
	document, err := built.Snapshot()
	if err != nil || document.Enums[0].Cases[0].LabelKey != "sort.second" {
		t.Fatalf("the listed definition does not decide: %+v, %v", document.Enums, err)
	}
}

func TestBuildRefusesAnUntranslatedLabelOfAUsedEnum(t *testing.T) {
	built, err := Build(t.Context(), choiceSources(t, slices.DeleteFunc(slices.Clone(choiceMessages), func(key i18n.MessageKey) bool { return key == "sort.first" })...))
	if built != nil || err == nil {
		t.Fatal("untranslated label exported")
	}
	findings, other := diagnostic.Findings(err)
	want := "contracts: [label-untranslated] enum " + choiceOwner + ".Sort case First: label key \"sort.first\""
	if len(other) != 0 || len(findings) != 1 || !strings.HasPrefix(findings[0].String(), want) {
		t.Fatalf("findings = %v, other = %v, want %s", findings, other, want)
	}
}
