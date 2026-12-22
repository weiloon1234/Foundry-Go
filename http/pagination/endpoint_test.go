package pagination_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	stdhttp "net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

type Item struct {
	Label string `json:"label"`
}
type filters struct{ Term value.Optional[string] }
type pageInput = pagination.Request[foundryhttp.NoPath, filters]

func itemJSON() contract.JSON[Item] {
	typ := reflect.TypeFor[Item]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSON[Item](contract.Schema{Root: id, Types: []contract.Type{
		{ID: id, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "label", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
}
func route() foundryhttp.Route[foundryhttp.NoPath] {
	return foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "items.index", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/items"))
}
func filterQuery() foundryhttp.Query[filters] {
	return foundryhttp.DefineQuery(foundryhttp.OptionalQueryParam("q", foundryhttp.StringQuery[string](), func(f *filters) *value.Optional[string] { return &f.Term }))
}
func numbered(config pagination.Config) pagination.NumberedEndpoint[foundryhttp.NoPath, filters, Item] {
	return pagination.DefineNumbered(route(), filterQuery(), itemJSON(), config)
}
func serve(t *testing.T, registration foundryhttp.RouteRegistration, target string) *httptest.ResponseRecorder {
	t.Helper()
	router, err := foundryhttp.NewRouter(registration)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", target, nil))
	return response
}
func decodeNumbered(t *testing.T, response *httptest.ResponseRecorder) pagination.NumberedResponse[Item] {
	t.Helper()
	var result pagination.NumberedResponse[Item]
	if response.Code != 200 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	// The exported contract must validate the actual bytes from native HTTP.
	if _, err := pagination.NumberedJSON(itemJSON()).Decode(t.Context(), response.Body.Bytes(), foundryhttp.DefaultEndpointLimits().Response); err != nil {
		t.Fatal(err)
	}
	return result
}
func TestNumberedDefaultsScopedLinksAndEmptyPages(t *testing.T) {
	t.Parallel()
	endpoint := pagination.Configure(numbered(pagination.DefaultConfig()), foundryhttp.Within(foundryhttp.DefineScope("/api", "api")))
	got := decodeNumbered(t, serve(t, pagination.Handle(endpoint, func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
		if in.Page != (orm.PageRequest{Number: 1, Size: 20}) {
			t.Error("default ORM request lost")
		}
		if text, _ := in.Filters.Term.Get(); text != "a+b / &" {
			t.Error("typed filter lost")
		}
		return orm.PageResult[Item]{Items: []Item{{Label: "getter value"}}, Number: in.Page.Number, Size: in.Page.Size, Total: 21, Pages: 2}, nil
	}), "http://untrusted.example/api/items?q=a%2Bb+%2F+%26"))
	next, ok := got.Links.Next.Get()
	if !ok || !got.Links.Previous.IsNull() {
		t.Fatal("navigation directions lost")
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.IsAbs() || parsed.Path != "/api/items" || parsed.Query().Get("q") != "a+b / &" || parsed.Query().Get("page") != "2" || parsed.Query().Get("per_page") != "20" {
		t.Fatalf("next=%q err=%v", next, err)
	}
	if got.Data[0].Label != "getter value" || got.Meta.Total != 21 || got.Meta.Pages != 2 {
		t.Fatal("DTO/metadata changed")
	}
	for _, number := range []int{1, 5} {
		got = decodeNumbered(t, serve(t, pagination.Handle(endpoint, func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
			return orm.PageResult[Item]{Number: in.Page.Number, Size: in.Page.Size}, nil
		}), "/api/items?page="+strconv.Itoa(number)))
		if got.Data == nil || len(got.Data) != 0 || got.Meta.Pages != 0 || !got.Links.Next.IsNull() {
			t.Fatal("empty page fabricated data/total/link")
		}
		if got.Links.Previous.IsNull() != (number == 1) {
			t.Fatal("beyond-last backward navigation lost")
		}
	}
}

// A page the handler finished is delivered with its links although the route
// deadline has expired.
func TestFinishedPageSurvivesAnExpiredDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		endpoint := pagination.Configure(numbered(pagination.DefaultConfig()), foundryhttp.Timeout(time.Second))
		got := decodeNumbered(t, serve(t, pagination.Handle(endpoint, func(ctx context.Context, in pageInput) (orm.PageResult[Item], error) {
			<-ctx.Done()
			return orm.PageResult[Item]{Items: []Item{{Label: "late"}}, Number: in.Page.Number, Size: in.Page.Size, Total: 21, Pages: 2}, nil
		}), "/items"))
		if next, ok := got.Links.Next.Get(); !ok || !strings.Contains(next, "page=2") {
			t.Fatal("late page lost its next link", next)
		}
	})
}
func TestPageInputFailuresDoNotCallService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw    string
		status int
		path   string
	}{
		{"page=0", 422, "/query/page"}, {"page=-1", 422, "/query/page"}, {"per_page=0", 422, "/query/per_page"}, {"per_page=101", 422, "/query/per_page"},
		{"page=" + strconv.Itoa(math.MaxInt) + "&per_page=2", 422, "/query"},
		{"page=bad", 400, "/query/page"}, {"page=1&page=2", 400, "/query/page"}, {"per_page=", 400, "/query/per_page"}, {"unknown=secret", 400, "/query"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			response := serve(t, pagination.Handle(numbered(pagination.DefaultConfig()), func(context.Context, pageInput) (orm.PageResult[Item], error) {
				t.Error("bad input reached service")
				return orm.PageResult[Item]{}, nil
			}), "/items?"+tc.raw)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.path) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body)
			}
		})
	}
}
func TestCustomNamesAndFilterValidationCompose(t *testing.T) {
	t.Parallel()
	config := pagination.DefaultConfig()
	config.NumberParam = "p"
	config.SizeParam = "limit"
	endpoint := pagination.ValidateFilters(numbered(config), validation.Rules(validation.DefineField("q", func(f filters) value.Optional[string] { return f.Term }), validation.Optional(validation.MinLength[string](3))))
	response := serve(t, pagination.Handle(endpoint, func(context.Context, pageInput) (orm.PageResult[Item], error) {
		t.Error("bad filter accepted")
		return orm.PageResult[Item]{}, nil
	}), "/items?q=x&p=1&limit=2")
	if response.Code != 422 || !strings.Contains(response.Body.String(), "/query/q") || strings.Contains(response.Body.String(), "/filters") {
		t.Fatalf("filter path=%s", response.Body)
	}
	response = serve(t, pagination.Handle(endpoint, func(context.Context, pageInput) (orm.PageResult[Item], error) {
		t.Error("page bounds replaced by filters")
		return orm.PageResult[Item]{}, nil
	}), "/items?q=okay&p=0")
	if response.Code != 422 || !strings.Contains(response.Body.String(), "/query/p") {
		t.Fatal("custom page rule lost")
	}
	location, err := pagination.URL(endpoint, t.Context(), foundryhttp.NoPath{}, filters{}, orm.PageRequest{Number: 2, Size: 7})
	if err != nil || location != "/items?limit=7&p=2" {
		t.Fatalf("URL=%q err=%v", location, err)
	}
	info, err := pagination.Inspect(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defaults := map[string]string{}
	for _, param := range info.Query {
		if text, set := param.DefaultURL.Get(); set {
			defaults[param.Name] = text
		}
	}
	if !reflect.DeepEqual(defaults, map[string]string{"p": "1", "limit": "20"}) {
		t.Fatalf("defaults=%v", defaults)
	}
}
func TestServicePageFailuresDoNotPublishSuccess(t *testing.T) {
	t.Parallel()
	for _, page := range []orm.PageResult[Item]{
		{}, {Number: 2, Size: 20}, {Number: 1, Size: 2}, {Number: 1, Size: 20, Total: 1, Pages: 0}, {Number: 1, Size: 20, Total: -1}, {Number: 1, Size: 20, Items: make([]Item, 21)},
	} {
		response := serve(t, pagination.Handle(numbered(pagination.DefaultConfig()), func(context.Context, pageInput) (orm.PageResult[Item], error) { return page, nil }), "/items")
		if response.Code != 500 || strings.Contains(response.Body.String(), `"data"`) {
			t.Fatalf("inconsistent result published: %d %s", response.Code, response.Body)
		}
	}
	private := errors.New("private service error")
	response := serve(t, pagination.Handle(numbered(pagination.DefaultConfig()), func(context.Context, pageInput) (orm.PageResult[Item], error) { return orm.PageResult[Item]{}, private }), "/items")
	if response.Code != 500 || strings.Contains(response.Body.String(), private.Error()) {
		t.Fatal("private service failure leaked")
	}
}
func TestSimplePagesDoNotInventTotals(t *testing.T) {
	t.Parallel()
	endpoint := pagination.DefineSimple(route(), filterQuery(), itemJSON(), pagination.DefaultConfig())
	response := serve(t, pagination.Handle(endpoint, func(_ context.Context, in pageInput) (orm.SimplePage[Item], error) {
		return orm.SimplePage[Item]{Items: []Item{{Label: "A"}, {Label: "B"}}, Number: in.Page.Number, Size: in.Page.Size, HasMore: true}, nil
	}), "/items?page=2&per_page=2&q=search")
	if response.Code != 200 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body)
	}
	var got pagination.SimpleResponse[Item]
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Links.Next.IsNull() || got.Links.Previous.IsNull() || !got.Meta.HasMore {
		t.Fatal("simple navigation lost")
	}
	if strings.Contains(response.Body.String(), "total") || strings.Contains(response.Body.String(), "last_page") {
		t.Fatal("simple page invented totals")
	}
	if _, err := pagination.SimpleJSON(itemJSON()).Decode(t.Context(), response.Body.Bytes(), foundryhttp.DefaultEndpointLimits().Response); err != nil {
		t.Fatal(err)
	}
	response = serve(t, pagination.Handle(endpoint, func(context.Context, pageInput) (orm.SimplePage[Item], error) {
		return orm.SimplePage[Item]{Number: 1, Size: 20, HasMore: true}, nil
	}), "/items")
	if response.Code != 500 {
		t.Fatal("impossible lookahead metadata accepted")
	}
}
func TestPaginationPublicLinksUseApprovedOrigin(t *testing.T) {
	t.Parallel()
	config := pagination.DefaultConfig()
	config.Links = pagination.PublicLinks
	handler := func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
		return orm.PageResult[Item]{Number: in.Page.Number, Size: in.Page.Size, Total: 21, Pages: 2}, nil
	}
	// A public policy approves this native HTTP origin, then chooses its configured
	// canonical HTTPS base. Missing policy cannot trust an arbitrary request Host.
	endpoint := numbered(config)
	missing := serve(t, pagination.Handle(endpoint, handler), "http://evil.example/items")
	if missing.Code != 500 {
		t.Fatal("unapproved origin used")
	}
	middleware := foundryhttp.PublicURLs(foundryhttp.PublicURLConfig{AllowedOrigins: []foundryhttp.Origin{"http://app.example", "https://app.example"}, Canonical: value.Set(foundryhttp.Origin("https://app.example"))})
	got := decodeNumbered(t, serve(t, pagination.Handle(pagination.Configure(endpoint, foundryhttp.Use(middleware)), handler), "http://app.example/items"))
	next, _ := got.Links.Next.Get()
	if !strings.HasPrefix(next, "https://app.example/items?") {
		t.Fatalf("unapproved link=%s", next)
	}
	router, err := foundryhttp.NewRouter(pagination.Handle(pagination.Configure(endpoint, foundryhttp.Use(middleware)), handler))
	if err != nil {
		t.Fatal(err)
	}
	var _ stdhttp.Handler = router
	// Global assembly without PublicURLs fails before serving any request.
	bare, err := foundryhttp.NewRouter(pagination.Handle(endpoint, handler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foundryhttp.ApplyMiddleware(bare); err == nil || !strings.Contains(err.Error(), "PublicURLs") {
		t.Fatalf("missing PublicURLs policy assembled: %v", err)
	}
	global, err := foundryhttp.ApplyMiddleware(bare, middleware)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	global.ServeHTTP(response, httptest.NewRequest("GET", "http://app.example/items", nil))
	if next, _ := decodeNumbered(t, response).Links.Next.Get(); !strings.HasPrefix(next, "https://app.example/items?") {
		t.Fatalf("global public link=%s", next)
	}
	// Relative links need no public origin policy.
	relative, err := foundryhttp.NewRouter(pagination.Handle(numbered(pagination.DefaultConfig()), handler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foundryhttp.ApplyMiddleware(relative); err != nil {
		t.Fatal(err)
	}
}
func TestNumberedPaginationBoundsOffsetDepth(t *testing.T) {
	t.Parallel()
	config := pagination.DefaultConfig()
	config.MaximumPage = 3
	endpoint := numbered(config)
	registration := pagination.Handle(endpoint, func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
		return orm.PageResult[Item]{Number: in.Page.Number, Size: in.Page.Size, Total: 1000, Pages: 50}, nil
	})
	if response := serve(t, registration, "/items?page=4"); response.Code != 422 || !strings.Contains(response.Body.String(), "/query/page") {
		t.Fatalf("deep page accepted: %d %s", response.Code, response.Body.String())
	}
	got := decodeNumbered(t, serve(t, registration, "/items?page=3"))
	if !got.Links.Next.IsNull() || got.Links.Previous.IsNull() {
		t.Fatalf("navigation beyond maximum page: %+v", got.Links)
	}
	if _, err := pagination.URL(endpoint, t.Context(), foundryhttp.NoPath{}, filters{}, orm.PageRequest{Number: 4, Size: 20}); err == nil {
		t.Fatal("URL generated beyond maximum page")
	}
	for _, maximum := range []int{-1, math.MaxInt} {
		invalid := pagination.DefaultConfig()
		invalid.MaximumPage = maximum
		if invalid.Validate() == nil {
			t.Fatalf("maximum page %d accepted", maximum)
		}
	}
	zero := pagination.DefaultConfig()
	zero.MaximumPage = 0
	if zero.Validate() != nil {
		t.Fatal("zero maximum page must select the default")
	}
	if response := serve(t, pagination.Handle(numbered(zero), func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
		return orm.PageResult[Item]{Number: in.Page.Number, Size: in.Page.Size}, nil
	}), "/items?page="+strconv.Itoa(pagination.DefaultMaximumPage+1)); response.Code != 422 {
		t.Fatalf("default maximum page not enforced: %d", response.Code)
	}
}
func TestNumberedEdgeLinksAndPageWindow(t *testing.T) {
	t.Parallel()
	pageOf := func(t *testing.T, location string) int {
		t.Helper()
		parsed, err := url.Parse(location)
		if err != nil || parsed.Query().Get("q") != "term" {
			t.Fatalf("link lost filters: %q %v", location, err)
		}
		number, err := strconv.Atoi(parsed.Query().Get("page"))
		if err != nil {
			t.Fatal(err)
		}
		return number
	}
	handler := func(pages int64) func(context.Context, pageInput) (orm.PageResult[Item], error) {
		return func(_ context.Context, in pageInput) (orm.PageResult[Item], error) {
			return orm.PageResult[Item]{Number: in.Page.Number, Size: in.Page.Size, Total: pages * int64(in.Page.Size), Pages: pages}, nil
		}
	}
	// Disabled by default: the wire shape is unchanged.
	plain := serve(t, pagination.Handle(numbered(pagination.DefaultConfig()), handler(9)), "/items?page=5&q=term")
	if body := plain.Body.String(); strings.Contains(body, `"first"`) || strings.Contains(body, `"last"`) || strings.Contains(body, `"window"`) {
		t.Fatalf("navigation links emitted without opt-in: %s", body)
	}
	config := pagination.DefaultConfig()
	config.EdgeLinks = true
	config.PageWindow = 2
	got := decodeNumbered(t, serve(t, pagination.Handle(numbered(config), handler(9)), "/items?page=5&q=term"))
	first, hasFirst := got.Links.First.Get()
	last, hasLast := got.Links.Last.Get()
	if !hasFirst || !hasLast || pageOf(t, first) != 1 || pageOf(t, last) != 9 {
		t.Fatalf("edge links=%+v", got.Links)
	}
	var window []int
	for _, link := range got.Links.Window {
		if pageOf(t, link.URL) != link.Number {
			t.Fatalf("window link mismatch: %+v", link)
		}
		window = append(window, link.Number)
	}
	if !reflect.DeepEqual(window, []int{3, 4, 5, 6, 7}) {
		t.Fatalf("window=%v", window)
	}
	// Windows clip at both ends; an empty result still links its single page.
	for _, tc := range []struct {
		target string
		pages  int64
		window []int
		last   int
	}{
		{"/items?page=1&q=term", 9, []int{1, 2, 3}, 9},
		{"/items?page=9&q=term", 9, []int{7, 8, 9}, 9},
		{"/items?page=1&q=term", 0, []int{1}, 1},
		{"/items?page=7&q=term", 2, []int{}, 2},
	} {
		got := decodeNumbered(t, serve(t, pagination.Handle(numbered(config), handler(tc.pages)), tc.target))
		window = []int{}
		for _, link := range got.Links.Window {
			window = append(window, link.Number)
		}
		last, _ := got.Links.Last.Get()
		if !reflect.DeepEqual(window, tc.window) || pageOf(t, last) != tc.last {
			t.Fatalf("%s pages=%d: window=%v last=%q", tc.target, tc.pages, window, last)
		}
	}
	// Links never point beyond MaximumPage.
	config.MaximumPage = 6
	got = decodeNumbered(t, serve(t, pagination.Handle(numbered(config), handler(50)), "/items?page=5&q=term"))
	window = nil
	for _, link := range got.Links.Window {
		window = append(window, link.Number)
	}
	if got.Links.Last.IsSet() || !reflect.DeepEqual(window, []int{3, 4, 5, 6}) {
		t.Fatalf("links beyond maximum page: last=%v window=%v", got.Links.Last, window)
	}
	// Simple pages have no count: only the first link applies.
	simple := pagination.DefineSimple(route(), filterQuery(), itemJSON(), config)
	response := serve(t, pagination.Handle(simple, func(_ context.Context, in pageInput) (orm.SimplePage[Item], error) {
		return orm.SimplePage[Item]{Items: []Item{{Label: "A"}}, Number: in.Page.Number, Size: in.Page.Size, HasMore: true}, nil
	}), "/items?page=2&per_page=1&q=term")
	var simpleGot pagination.SimpleResponse[Item]
	if err := json.Unmarshal(response.Body.Bytes(), &simpleGot); err != nil || response.Code != 200 {
		t.Fatalf("status=%d err=%v", response.Code, err)
	}
	if first, ok := simpleGot.Links.First.Get(); !ok || pageOf(t, first) != 1 || simpleGot.Links.Last.IsSet() || simpleGot.Links.Window != nil {
		t.Fatalf("simple navigation=%+v", simpleGot.Links)
	}
	if _, err := pagination.SimpleJSON(itemJSON()).Decode(t.Context(), response.Body.Bytes(), foundryhttp.DefaultEndpointLimits().Response); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{-1, pagination.MaximumPageWindow + 1} {
		invalid := pagination.DefaultConfig()
		invalid.PageWindow = size
		if invalid.Validate() == nil {
			t.Fatalf("page window %d accepted", size)
		}
	}
}
func TestInvalidPaginationDeclarationsFailAssembly(t *testing.T) {
	t.Parallel()
	configurations := []pagination.Config{{}, pagination.DefaultConfig(), pagination.DefaultConfig(), pagination.DefaultConfig()}
	configurations[1].MaximumSize = orm.MaxPageSize + 1
	configurations[2].NumberParam = "per_page"
	configurations[3].DefaultSize = 101
	for _, config := range configurations {
		endpoint := numbered(config)
		if pagination.Validate(endpoint) == nil {
			t.Fatal("invalid config accepted")
		}
		if _, err := foundryhttp.NewRouter(pagination.Handle(endpoint, func(context.Context, pageInput) (orm.PageResult[Item], error) { return orm.PageResult[Item]{}, nil })); err == nil {
			t.Fatal("invalid config assembled")
		}
	}
	if _, err := foundryhttp.NewRouter(pagination.Handle(numbered(pagination.DefaultConfig()), nil)); err == nil {
		t.Fatal("nil handler accepted")
	}
	overlap := foundryhttp.DefineQuery(foundryhttp.QueryParam("page", foundryhttp.StringQuery[string](), func(f *Item) *string { return &f.Label }))
	if pagination.Validate(pagination.DefineNumbered(route(), overlap, itemJSON(), pagination.DefaultConfig())) == nil {
		t.Fatal("overlapping filter/pagination name accepted")
	}
	if pagination.Validate(pagination.DefineNumbered(route(), filterQuery(), contract.JSON[Item]{}, pagination.DefaultConfig())) == nil {
		t.Fatal("invalid item contract accepted")
	}
}
