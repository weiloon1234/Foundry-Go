package http

import (
	"context"
	"encoding/json"
	"errors"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestRejectBodyAnswersAtTheFieldPath(t *testing.T) {
	t.Parallel()
	type profile struct{ Email value.Optional[string] }
	email := validation.WithLabel(validation.DefineField("contact/email", func(p profile) value.Optional[string] { return p.Email }), "Email address")
	taken := validation.Spec{ID: "users.email_taken", Message: "This email address is already used."}
	answer := func(err error) (ErrorResponse, int) {
		t.Helper()
		response := httptest.NewRecorder()
		if writeErr := WriteError(response, httptest.NewRequest(stdhttp.MethodPost, "/users", nil), err); writeErr != nil {
			t.Fatal(writeErr)
		}
		var failure ErrorResponse
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
			t.Fatal(err)
		}
		return failure, response.Code
	}
	for name, rejection := range map[string]struct {
		rejection validation.Rejection
		message   string
	}{
		"declared text": {validation.Reject(""), taken.Message},
		"own text":      {validation.Reject("Choose another address."), "Choose another address."},
	} {
		failure, status := answer(RejectBody(t.Context(), email, taken, rejection.rejection))
		want := contract.Issue{Path: "/body/contact~1email", Code: "users.email_taken", Message: rejection.message, Label: "Email address"}
		if status != 422 || failure.Code != ValidationFailed || len(failure.Issues) != 1 || failure.Issues[0] != want {
			t.Errorf("%s: %d %+v", name, status, failure)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, test := range map[string]struct {
		err    error
		status int
	}{
		"zero rejection":   {RejectBody(t.Context(), email, taken, validation.Rejection{}), 500},
		"reserved rule ID": {RejectBody(t.Context(), email, validation.Spec{ID: "foundry.unique", Message: "Used."}, validation.Reject("")), 500},
		"undefined field":  {RejectBody(t.Context(), validation.Field[profile, string]{}, taken, validation.Reject("")), 500},
		"canceled request": {RejectBody(canceled, email, taken, validation.Reject("")), 503},
	} {
		if failure, status := answer(test.err); status != test.status || len(failure.Issues) != 0 {
			t.Errorf("%s: %d %+v (%v)", name, status, failure, test.err)
		}
	}
	var cause *fault.Error
	if err := RejectBody(t.Context(), email, taken, validation.Rejection{}); !errors.As(err, &cause) || !strings.Contains(cause.Error(), "pass validation.Reject") {
		t.Error("the zero rejection does not name the next step", err)
	}
}

// RejectedNameArgs are the arguments of a generated message, as an application declares them.
type RejectedNameArgs struct {
	Name string `json:"name"`
}

// Only a generated message has a translation; a text of the spec or of Reject has none.
func TestRejectBodyUsesTheLanguageOfTheRequest(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[RejectedNameArgs]()
	root := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	taken := message.Define("users.name_taken", contract.DefineJSON[RejectedNameArgs](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "name", Type: "text", Required: true}}},
		{ID: "text", Kind: contract.StringKind},
	}}), message.Options{})
	definition, err := taken.Definition()
	if err != nil {
		t.Fatal(err)
	}
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, append(MessageDefinitions(), definition, i18n.MessageDefinition{Key: "fields.name"}), map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"ms": {
		"fields.name": {Text: "Nama"}, "http.error.validation_failed": {Text: "Pengesahan gagal"}, "users.name_taken": {Text: "{{name}} sudah digunakan."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	name := validation.WithLabelKey(validation.DefineField("name", func(v EndpointPatch) string { return v.Name }), "fields.name")
	for want, rejection := range map[string]validation.Rejection{
		"Used.":                  validation.Reject(""),
		"Choose another.":        validation.Reject("Choose another."),
		"valid sudah digunakan.": validation.RejectWith(taken, RejectedNameArgs{Name: "valid"}),
	} {
		router, err := NewRouter(patchEndpoint().Handle(func(ctx context.Context, _ endpointRequest) (EndpointReply, error) {
			return EndpointReply{}, RejectBody(ctx, name, validation.Spec{ID: "users.name_taken", Message: "Used."}, rejection)
		}))
		if err != nil {
			t.Fatal(err)
		}
		handler, err := ApplyMiddleware(router, Locale(catalog))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(stdhttp.MethodPatch, "/items/"+endpointUserID, strings.NewReader(`{"name":"valid"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept-Language", "ms")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		failure := decodeFailure(t, response)
		issue := contract.Issue{Path: "/body/name", Code: "users.name_taken", Message: want, Label: "Nama", LabelKey: "fields.name"}
		if response.Code != 422 || failure.Message != "Pengesahan gagal" || len(failure.Issues) != 1 || failure.Issues[0] != issue {
			t.Errorf("%q: %d %+v", want, response.Code, failure)
		}
	}
}
