package typescript

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

type CursorOrder struct {
	Label string `json:"label"`
}

func cursorRoute(id, path string) foundryhttp.Route[foundryhttp.NoPath] {
	return foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: foundryhttp.RouteID(id), Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath(path))
}

func cursorList(id, path string, config pagination.CursorConfig) foundryhttp.RouteRegistration {
	filters := foundryhttp.DefineQuery(foundryhttp.QueryParam("status", foundryhttp.StringQuery[string](), func(status *string) *string { return status }))
	order := contract.TypeID(reflect.TypeFor[CursorOrder]().PkgPath() + ".CursorOrder")
	item := contract.DefineJSON[CursorOrder](contract.Schema{Root: order, Types: []contract.Type{
		{ID: order, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "label", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
	return pagination.Handle(pagination.DefineCursor[CursorOrder](cursorRoute(id, path), filters, item, config), func(context.Context, pagination.CursorRequest[foundryhttp.NoPath, string, CursorOrder]) (pagination.CursorResult[CursorOrder, CursorOrder], error) {
		panic("export invoked handler")
	})
}

func renderRoutes(t *testing.T, routes ...foundryhttp.RouteRegistration) []byte {
	t.Helper()
	router, err := foundryhttp.NewRouter(routes...)
	if err != nil {
		t.Fatal(err)
	}
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{{Key: pagination.SizeLabelKey}}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {pagination.SizeLabelKey: {Text: "Page size"}}})
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router, Catalog: catalog})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

// The request takes a cursor and the response has links; the helper joins them
// with the parameter names that the operation declares.
func TestCursorQueryReadsTheLinkOfItsOperation(t *testing.T) {
	renamed := pagination.DefaultCursorConfig()
	renamed.AfterParam, renamed.BeforeParam = "from", "until"
	ping := foundryhttp.DefineEndpoint(cursorRoute("ping", "/ping"), foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, contract.StringJSON[string]())).Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (string, error) {
		panic("export invoked handler")
	})
	if output := renderRoutes(t, ping); strings.Contains(string(output), "cursorQuery") {
		t.Fatal("a client without cursor pages has a cursor helper")
	}
	output := renderRoutes(t, ping, cursorList("orders.list", "/orders", pagination.DefaultCursorConfig()), cursorList("events.list", "/events", renamed))
	output = append(output, `
export async function nextOrders(client: API, link: string | null) {
  return client.ordersList({ query: { status: "paid", ...cursorQuery("ordersList", link) } });
}
export const eventCursor: string | undefined = cursorQuery("eventsList", "/events?until=u1")?.until;
// @ts-expect-error an operation without a cursor
export const noCursor = () => cursorQuery("ping", "/ping");
// @ts-expect-error the parameter of the other operation
export const otherName = () => cursorQuery("eventsList", null)?.after;
`...)
	runReleaseTypeScript(t, output, `
assert.deepEqual(sdk.cursorQuery("ordersList", "/orders?after=eyJ2%2B%3D&per_page=1&status=paid"), {after: "eyJ2+="});
assert.deepEqual(sdk.cursorQuery("ordersList", "https://api.example.test/v1/orders?before=b1"), {before: "b1"});
assert.equal(sdk.cursorQuery("ordersList", null), undefined);
assert.equal(sdk.cursorQuery("ordersList", undefined), undefined);
assert.equal(sdk.eventCursor, "u1");
for (const link of ["/orders?per_page=1", "/orders?after=", "/events?until=u1"]) assert.throws(() => sdk.cursorQuery("ordersList", link), sdk.ContractError, link);
let sent;
const client = sdk.createClient(async request => { sent = request.url; throw new Error("sent"); });
await assert.rejects(sdk.nextOrders(client, "/orders?after=a1&per_page=1&status=paid"));
assert.equal(sent, "/orders?after=a1&status=paid");
await assert.rejects(sdk.nextOrders(client, null));
assert.equal(sent, "/orders?status=paid");
`)
}
