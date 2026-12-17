package reporting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/datatable"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// The rule table reads the application clock and answers an over-limit filter
// with a translated 422 that names the filter, while other failures stay 500.
func TestRuleFilterUsesApplicationClockAndRefusesWithValidationIssue(t *testing.T) {
	now := time.Date(2033, 4, 5, 6, 7, 8, 0, time.UTC)
	db, err := postgres.Open(t.Context(), pgtest.Config(t), database.WithClock(testkit.NewClock(now)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	schema := pgtest.Namespace(t, db)
	operator, err := model.ParseID[Operator]("0193fd8c-2075-7000-8000-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	fill := func(statements ...string) {
		t.Helper()
		if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
			for _, statement := range append([]string{`SET LOCAL search_path TO "` + schema + `"`}, statements...) {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	fill(`CREATE TABLE report_members (id uuid PRIMARY KEY, tenant_id bigint NOT NULL, name text NOT NULL, nickname text, state text NOT NULL, balance numeric NOT NULL, deleted_at timestamptz)`,
		`INSERT INTO report_members SELECT gen_random_uuid(), 7, 'member', NULL, 'active', 1, NULL FROM generate_series(1, 1000)`)

	var judged time.Time
	table := membersByRule(func(_ Member, at time.Time) bool { judged = at; return true })
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	description, err := TooManyMembersMessage().Description()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{description.Message}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": {description.Message.Key: {Text: "Narrow the list to {{limit}} members."}},
		"ms": {description.Message.Key: {Text: "Hadkan senarai kepada {{limit}} ahli."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := datatable.DefaultConfig()
	config.Schema, config.TempDir = schema, t.TempDir()
	manager, err := datatable.New(datatable.Dependencies{Database: db, Locales: locales, Labels: func(_ context.Context, _ i18n.LocaleID, key i18n.MessageKey) (string, error) {
		return string(key), nil
	}}, config, table.Registration())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.rule.query", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/rule"))
	authority := Authority{actor: Operator{ID: operator, TenantID: 7, Active: true, CanView: true, CanExport: true}, resolved: true}
	downloadRoute := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "reports.rule.download", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/rule/download"))
	download := datatable.DownloadEndpoint(table, downloadRoute, datatable.DownloadQueryDescriptor(), foundryhttp.DownloadResponse("text/csv; charset=utf-8")).Handle(func(ctx context.Context, in foundryhttp.Input[foundryhttp.NoPath, datatable.DownloadQuery, foundryhttp.NoBody]) (foundryhttp.Download, error) {
		request, err := datatable.DecodeRequest(ctx, []byte(in.Query.Request))
		if err != nil {
			return foundryhttp.Download{}, err
		}
		return table.Download(ctx, manager, authority, request, datatable.ExportOptions{Format: in.Query.Format})
	})
	router, err := foundryhttp.NewRouter(download, datatable.QueryEndpoint(table, route, foundryhttp.EmptyQuery()).Handle(func(ctx context.Context, in foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, datatable.Request]) (pagination.NumberedResponse[MemberRow], error) {
		page, err := table.Query(ctx, manager, authority, in.Body)
		return pagination.NumberedResponse[MemberRow]{Data: page.Items, Meta: pagination.NumberedMeta{Number: page.Number, Size: page.Size, Total: page.Total, Pages: page.Pages}}, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := foundryhttp.ApplyMiddleware(router, foundryhttp.Locale(catalog))
	if err != nil {
		t.Fatal(err)
	}
	post := func(language, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/rule", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept-Language", language)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	open := func(language, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", "/rule/download?"+url.Values{"format": {"csv"}, "request": {body}}.Encode(), nil)
		request.Header.Set("Accept-Language", language)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	const filter = `{"column":"matchesRule","op":"eq","values":["true"]}`
	if response := post("en", `{"filters":[`+filter+`]}`); response.Code != 200 || !judged.Equal(now) {
		t.Fatal(response.Code, response.Body.String())
	}
	if response := open("en", `{"filters":[`+filter+`]}`); response.Code != 200 || strings.Count(response.Body.String(), "member") < 1000 {
		t.Fatal(response.Code, response.Body.Len())
	}
	fill(`INSERT INTO report_members VALUES (gen_random_uuid(), 7, 'one more', NULL, 'active', 1, NULL)`)
	for language, text := range map[string]string{"en": "Narrow the list to 1000 members.", "ms": "Hadkan senarai kepada 1000 ahli."} {
		for path, body := range map[string]string{
			"/filters/0":            `{"filters":[` + filter + `]}`,
			"/filters/1/children/1": fmt.Sprintf(`{"filters":[{"column":"name","op":"eq","values":["member"]},{"op":"or","children":[{"column":"name","op":"eq","values":["x"]},%s]}]}`, filter),
		} {
			// A query carries the table request in its body, a download in a parameter.
			for carrier, response := range map[string]*httptest.ResponseRecorder{"/body": post(language, body), "/query/request": open(language, body)} {
				var failure struct {
					Issues []contract.Issue `json:"issues"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || response.Code != 422 {
					t.Fatal(carrier, response.Code, response.Body.String(), err)
				}
				want := []contract.Issue{{Path: carrier + path, Code: contract.IssueCode(datatable.FilterRefusedRule), Message: text}}
				if !reflect.DeepEqual(failure.Issues, want) {
					t.Fatalf("issues: %+v in %s", failure.Issues, response.Body.String())
				}
			}
		}
	}
	fill(`ALTER TABLE report_members RENAME COLUMN state TO previous_state`)
	if response := post("en", `{"filters":[`+filter+`]}`); response.Code != 500 || strings.Contains(response.Body.String(), "state") || strings.Contains(response.Body.String(), string(datatable.FilterRefusedRule)) {
		t.Fatal("another failure was reported as a refusal", response.Code, response.Body.String())
	}
}
