package openapi_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type limitedAddress struct {
	City string `json:"city"`
}

type limitedOrder struct {
	Amount  int64          `json:"amount_cents"`
	Name    string         `json:"name"`
	Note    string         `json:"note"`
	Tags    []string       `json:"tags"`
	Address limitedAddress `json:"address"`
}

type limitedQuery struct {
	PerPage int
	IDs     []string
	Search  string
}

func limitedOrderJSON() contract.JSON[limitedOrder] {
	return contract.DefineJSONField[limitedOrder](contract.Schema{Root: "example.Order", Types: []contract.Type{
		{ID: "example.Order", Kind: contract.ObjectKind, Properties: []contract.Property{
			{Name: "amount_cents", Type: "example.Cents", Required: true}, {Name: "name", Type: "string", Required: true},
			{Name: "note", Type: "string", Required: true}, {Name: "tags", Type: "example.Tags", Required: true},
			{Name: "address", Type: "example.Address", Required: true},
		}},
		{ID: "example.Address", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "city", Type: "string", Required: true}}},
		{ID: "example.Tags", Kind: contract.ArrayKind, Element: "string"},
		{ID: "example.Cents", Kind: contract.IntegerKind, Bits: 64, Signed: true},
		{ID: "string", Kind: contract.StringKind},
	}})
}

func limitedOrderRules(amount int64) []validation.Rule[limitedOrder] {
	name := validation.DefineField("name", func(o limitedOrder) string { return o.Name })
	note := validation.DefineField("note", func(o limitedOrder) string { return o.Note })
	city := validation.DefineField("city", func(a limitedAddress) string { return a.City })
	return []validation.Rule[limitedOrder]{
		validation.Rules(validation.DefineField("amount_cents", func(o limitedOrder) int64 { return o.Amount }), validation.Min(amount)),
		validation.Rules(name, validation.Bail(validation.NonBlank[string](), validation.MaxLength[string](80), validation.MaxLength[string](40))),
		validation.When(validation.Rules(name, validation.MinLength[string](5)), validation.Rules(note, validation.MaxLength[string](9))),
		validation.Rules(validation.DefineField("tags", func(o limitedOrder) []string { return o.Tags }), validation.MaxItems[[]string](5), validation.Each[[]string](validation.MaxLength[string](20))),
		validation.Rules(validation.DefineField("address", func(o limitedOrder) limitedAddress { return o.Address }), validation.Rules(city, validation.MaxBytes[string](60))),
	}
}

func createOrder[R any](id, path string, response contract.JSON[R], rules ...validation.Rule[limitedOrder]) foundryhttp.RouteRegistration {
	query := foundryhttp.DefineQuery(
		foundryhttp.DefaultQueryParam("per_page", foundryhttp.IntegerQuery[int](), 20, func(q *limitedQuery) *int { return &q.PerPage }),
		foundryhttp.RepeatedQueryParam("ids", foundryhttp.StringQuery[string](), func(q *limitedQuery) *[]string { return &q.IDs }),
		foundryhttp.QueryParam("search", foundryhttp.StringQuery[string](), func(q *limitedQuery) *string { return &q.Search }),
	)
	endpoint := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: foundryhttp.RouteID(id), Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath(path)), query, foundryhttp.JSONBody(limitedOrderJSON()), foundryhttp.JSONResponse(201, response))
	endpoint = foundryhttp.ValidateQuery(endpoint,
		validation.Rules(validation.DefineField("per_page", func(q limitedQuery) int { return q.PerPage }), validation.Min(1), validation.Max(100)),
		validation.Rules(validation.DefineField("ids", func(q limitedQuery) []string { return q.IDs }), validation.MaxItems[[]string](3), validation.Each[[]string](validation.MaxLength[string](8))),
	)
	return foundryhttp.ValidateBody(endpoint, rules...).Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, limitedQuery, limitedOrder]) (R, error) {
		panic("export invoked handler")
	})
}

// limitedDocument renders the routes. The result finds an object by its path in the
// document, a list of parameters as an object of their schemas by name.
func limitedDocument(t *testing.T, routes ...foundryhttp.RouteRegistration) func(path ...string) map[string]any {
	t.Helper()
	router, err := foundryhttp.NewRouter(routes...)
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	data, err := openapi.Render(source, openapi.Options{Title: "Orders", APIVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	return func(path ...string) map[string]any {
		t.Helper()
		value := document
		for _, name := range path {
			if parameters, list := value[name].([]any); list {
				value = make(map[string]any)
				for _, parameter := range parameters {
					value[parameter.(map[string]any)["name"].(string)] = parameter.(map[string]any)["schema"]
				}
				continue
			}
			next, ok := value[name].(map[string]any)
			if !ok {
				t.Fatalf("%v has no object at %s", path, name)
			}
			value = next
		}
		return value
	}
}

// hexCodec writes a text as hexadecimal bytes, so its URL text is longer than the value.
type hexCodec struct{}

func (hexCodec) Parse(text string) (string, error) {
	data, err := hex.DecodeString(text)
	return string(data), err
}

func (hexCodec) Format(code string) (string, error) { return hex.EncodeToString([]byte(code)), nil }

type limitedCodes struct {
	Code  string
	Codes []string
}

// A bound of the value would refuse URL text that the codec accepts.
func TestOpenAPIKeepsBoundsOfAValueFromCustomURLText(t *testing.T) {
	codec := foundryhttp.DescribeURL(hexCodec{}, contract.DefineScalar[string](contract.Type{ID: "example.Code", Kind: contract.StringKind}))
	one := foundryhttp.QueryParam("code", codec, func(c *limitedCodes) *string { return &c.Code })
	many := foundryhttp.RepeatedQueryParam("codes", codec, func(c *limitedCodes) *[]string { return &c.Codes })
	rules := []validation.Rule[limitedCodes]{
		validation.Rules(validation.DefineField("code", func(c limitedCodes) string { return c.Code }), validation.MaxLength[string](4)),
		validation.Rules(validation.DefineField("codes", func(c limitedCodes) []string { return c.Codes }), validation.MaxItems[[]string](3), validation.Each[[]string](validation.MaxLength[string](4))),
	}
	route := func(id, path string) foundryhttp.Route[foundryhttp.NoPath] {
		return foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: foundryhttp.RouteID(id), Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath(path))
	}
	query := foundryhttp.ValidateQuery(foundryhttp.DefineEndpoint(route("codes.query", "/query"), foundryhttp.DefineQuery(one, many), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204)), rules...)
	form := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(route("codes.form", "/form"), foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(foundryhttp.DefineMultipart(foundryhttp.TextPart(one), foundryhttp.TextPart(many))), foundryhttp.EmptyResponse(204)), rules...)
	document := limitedDocument(t,
		query.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, limitedCodes, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
			panic("export invoked handler")
		}),
		form.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, limitedCodes]) (foundryhttp.NoContent, error) {
			panic("export invoked handler")
		}),
	)
	for place, schemas := range map[string]map[string]any{
		"query": document("paths", "/query", "post", "parameters"),
		"form":  document("paths", "/form", "post", "requestBody", "content", "multipart/form-data", "schema", "properties"),
	} {
		code := schemas["code"].(map[string]any)
		if value := code["x-foundry-value"]; value == nil || !reflect.DeepEqual(code, map[string]any{"type": "string", "x-foundry-value": value}) {
			t.Errorf("%s code = %v, want no bound", place, code)
		}
		if want := (map[string]any{"type": "array", "maxItems": 3.0, "items": code}); !reflect.DeepEqual(schemas["codes"], want) {
			t.Errorf("%s codes = %v, want %v", place, schemas["codes"], want)
		}
	}
}

type limitedText struct {
	Text string `json:"text"`
}

type preparedParams struct{ Code, Note string }

type preparedInput = foundryhttp.Input[limitedText, preparedParams, limitedText]

// The rules of a prepared endpoint judge what its hook returns. A bound of the
// document would refuse the text that the hook shortens first.
func TestOpenAPIKeepsBoundsOfPreparedValuesFromWhatIsSent(t *testing.T) {
	short := validation.MaxLength[string](4)
	text := validation.Rules(validation.DefineField("text", func(v limitedText) string { return v.Text }), short)
	body := contract.DefineJSONField[limitedText](contract.Schema{Root: "example.Prepared", Types: []contract.Type{
		{ID: "example.Prepared", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "text", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
	path := foundryhttp.DefinePath("/prepared/{text}", foundryhttp.Param("text", foundryhttp.StringPath[string](), func(p *limitedText) *string { return &p.Text }))
	endpoint := foundryhttp.DefineEndpoint(
		foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "prepared", Method: foundryhttp.POST, Access: foundryhttp.Public}, path),
		foundryhttp.DefineQuery(
			foundryhttp.QueryParam("code", foundryhttp.StringQuery[string](), func(p *preparedParams) *string { return &p.Code }),
			foundryhttp.HeaderParam("X-Note", foundryhttp.StringQuery[string](), func(p *preparedParams) *string { return &p.Note }),
		),
		foundryhttp.JSONBody(body), foundryhttp.EmptyResponse(204))
	endpoint = foundryhttp.ValidatePath(endpoint, text)
	endpoint = foundryhttp.ValidateQuery(endpoint, validation.Rules(validation.DefineField("code", func(p preparedParams) string { return p.Code }), short))
	endpoint = foundryhttp.ValidateHeaders(endpoint, validation.Rules(validation.DefineField("X-Note", func(p preparedParams) string { return p.Note }), short))
	endpoint = foundryhttp.ValidateBody(endpoint, text)
	endpoint = foundryhttp.PrepareEndpoint(endpoint, func(_ context.Context, in preparedInput) (preparedParams, limitedText, error) {
		return preparedParams{Code: strings.Trim(in.Query.Code, "-"), Note: strings.Trim(in.Query.Note, "-")}, limitedText{strings.Trim(in.Body.Text, "-")}, nil
	})
	route := endpoint.Handle(func(context.Context, preparedInput) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	})

	router, err := foundryhttp.NewRouter(route)
	if err != nil {
		t.Fatal(err)
	}
	for path, status := range map[string]int{"/prepared/abcd": stdhttp.StatusNoContent, "/prepared/-abcd-": stdhttp.StatusUnprocessableEntity} {
		request := httptest.NewRequest("POST", path+"?code=--abcd--", strings.NewReader(`{"text":"--abcd--"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Note", "--abcd--")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != status {
			t.Errorf("POST %s = %d %s, want %d", path, response.Code, response.Body, status)
		}
	}

	document := limitedDocument(t, route)
	parameters := document("paths", "/prepared/{text}", "post", "parameters")
	for name, schema := range map[string]any{"code": parameters["code"], "X-Note": parameters["X-Note"], "body text": component(document, "example.Prepared")["text"]} {
		if len(schema.(map[string]any)) != 1 {
			t.Errorf("%s = %v, want the reference alone", name, schema)
		}
	}
	if schema := parameters["text"].(map[string]any); schema["maxLength"] != 4.0 {
		t.Errorf("path text = %v, want its bound", schema)
	}
}

func component(document func(...string) map[string]any, id string) map[string]any {
	for _, schema := range document("components", "schemas") {
		if schema.(map[string]any)["x-foundry-type-id"] == id {
			return schema.(map[string]any)["properties"].(map[string]any)
		}
	}
	return nil
}

// Tools that ignore x-foundry-validation must not call a value valid that the
// server refuses.
func TestOpenAPIStatesPlainBoundsAsKeywords(t *testing.T) {
	document := limitedDocument(t, createOrder("orders.create", "/orders", contract.StringJSON[string](), limitedOrderRules(1)...), createOrder("orders.replace", "/orders/replace", contract.StringJSON[string](), limitedOrderRules(1)...))
	reference := func(id string, keywords map[string]any) map[string]any {
		for name, schema := range document("components", "schemas") {
			if schema.(map[string]any)["x-foundry-type-id"] == id {
				keywords["$ref"] = "#/components/schemas/" + name
			}
		}
		return keywords
	}
	for path, want := range map[string]map[string]any{
		"/orders": {"minimum": 1.0, "maximum": 100.0, "default": 20.0}, "/orders/replace": {"minimum": 1.0, "maximum": 100.0, "default": 20.0},
	} {
		parameters := document("paths", path, "post", "parameters")
		delete(parameters["per_page"].(map[string]any), "$ref")
		if !reflect.DeepEqual(parameters["per_page"], want) {
			t.Errorf("%s per_page = %v, want %v", path, parameters["per_page"], want)
		}
		if want := (map[string]any{"type": "array", "maxItems": 3.0, "items": reference("string", map[string]any{"maxLength": 8.0})}); !reflect.DeepEqual(parameters["ids"], want) {
			t.Errorf("%s ids = %v, want %v", path, parameters["ids"], want)
		}
		if want := reference("string", map[string]any{}); !reflect.DeepEqual(parameters["search"], want) {
			t.Errorf("%s search = %v, want %v", path, parameters["search"], want)
		}
	}
	if want, got := (map[string]any{
		"amount_cents": reference("example.Cents", map[string]any{"minimum": 1.0}),
		"name":         reference("string", map[string]any{"minLength": 1.0, "maxLength": 40.0}),
		"note":         reference("string", map[string]any{}),
		"tags":         reference("example.Tags", map[string]any{"maxItems": 5.0, "items": reference("string", map[string]any{"maxLength": 20.0})}),
		"address":      reference("example.Address", map[string]any{}),
	}), component(document, "example.Order"); !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if want, got := (map[string]any{"city": reference("string", map[string]any{"maxLength": 60.0})}), component(document, "example.Address"); !reflect.DeepEqual(got, want) {
		t.Errorf("address = %v, want %v", got, want)
	}
}

// A component describes every place that refers to it, so a bound of one request
// must not become a promise about a response or about another request.
func TestOpenAPIKeepsBoundsOutOfSharedComponents(t *testing.T) {
	for name, routes := range map[string][]foundryhttp.RouteRegistration{
		"response":     {createOrder("orders.create", "/orders", limitedOrderJSON(), limitedOrderRules(1)...)},
		"other bounds": {createOrder("orders.create", "/orders", contract.StringJSON[string](), limitedOrderRules(1)...), createOrder("orders.replace", "/orders/replace", contract.StringJSON[string](), limitedOrderRules(2)...)},
	} {
		document := limitedDocument(t, routes...)
		for _, id := range []string{"example.Order", "example.Address"} {
			for property, schema := range component(document, id) {
				if len(schema.(map[string]any)) != 1 {
					t.Errorf("%s: %s.%s = %v, want the reference alone", name, id, property, schema)
				}
			}
		}
		if perPage := document("paths", "/orders", "post", "parameters", "per_page"); perPage["maximum"] != 100.0 {
			t.Errorf("%s: per_page = %v", name, perPage)
		}
	}
}

// Two requests with the same bounds keep them when only one of them also has a
// rule that no keyword can state.
func TestOpenAPIKeepsBoundsBesideARuleWithoutKeyword(t *testing.T) {
	bound := validation.Rules(validation.DefineField("name", func(o limitedOrder) string { return o.Name }), validation.MaxLength[string](40))
	pattern := validation.Matches[string]("^a")
	for place, rule := range map[string]validation.Rule[limitedOrder]{
		"field":      validation.Rules(validation.DefineField("note", func(o limitedOrder) string { return o.Note }), pattern),
		"list items": validation.Rules(validation.DefineField("tags", func(o limitedOrder) []string { return o.Tags }), validation.Each[[]string](pattern)),
		"nested DTO": validation.Rules(validation.DefineField("address", func(o limitedOrder) limitedAddress { return o.Address }), validation.Rules(validation.DefineField("city", func(a limitedAddress) string { return a.City }), pattern)),
	} {
		document := limitedDocument(t, createOrder("orders.create", "/orders", contract.StringJSON[string](), bound, rule), createOrder("orders.replace", "/orders/replace", contract.StringJSON[string](), bound))
		if name := component(document, "example.Order")["name"].(map[string]any); name["maxLength"] != 40.0 {
			t.Errorf("%s: name = %v, want its bound", place, name)
		}
	}
}
