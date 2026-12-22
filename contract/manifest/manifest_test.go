package manifest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

func endpoint(t *testing.T, id foundryhttp.RouteID, path string) foundryhttp.RouteRegistration {
	t.Helper()
	d := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: id, Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath(path)), foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(201, contract.StringJSON[string]()))
	return d.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (string, error) {
		t.Fatal("metadata invoked handler")
		return "", nil
	})
}

func TestManifestUsesRegisteredMetadataAndSurvivesSerialization(t *testing.T) {
	router, err := foundryhttp.NewRouter(endpoint(t, "profile.show", "/profile"), endpoint(t, "health", "/health"))
	if err != nil {
		t.Fatal(err)
	}
	channel := websocket.Public[struct{}]("orders", websocket.DefineRooms(foundryhttp.StringPath[string]()))
	event := websocket.DefineOutgoing(channel, "updated", contract.StringJSON[string]())
	registry, err := websocket.NewRegistry(websocket.Register(channel, event.Registration()))
	if err != nil {
		t.Fatal(err)
	}
	realtime, err := websocket.DescribeClient(registry, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router, Realtime: &realtime})
	if err != nil {
		t.Fatal(err)
	}
	data, err := frozen.JSON()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := manifest.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := restored.JSON()
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("serialized manifest is not canonical", err)
	}
	document, err := restored.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(document.HTTP) != 2 || document.HTTP[1].Name != "profileShow" || document.HTTP[1].Status != 201 || document.HTTP[1].Response.Type != "string" {
		t.Fatal("route metadata changed")
	}
	if document.HTTP[0].Path == nil || document.HTTP[0].Query == nil {
		t.Fatal("empty parameter lists are not JSON arrays")
	}
	if document.Realtime.Channels[0].Events[0].Direction != websocket.ServerToClient || document.Realtime.Channels[0].Events[0].Payload != "string" {
		t.Fatal("realtime direction or schema changed")
	}
	document.HTTP[0].Route.ID = "changed"
	data[0] = '!'
	stable, _ := frozen.JSON()
	if !bytes.Equal(stable, again) {
		t.Fatal("snapshot or JSON shares manifest storage")
	}
}

func TestManifestRejectsConflictsReferencesVersionsAndAmbiguousNames(t *testing.T) {
	conflict := contract.Schema{Root: "string", Types: []contract.Type{{ID: "string", Kind: contract.IntegerKind, Bits: 32, Signed: true}}}
	if _, err := manifest.Build(t.Context(), manifest.Sources{Schemas: []contract.Schema{conflict}}); err == nil {
		t.Fatal("schema conflict accepted")
	}
	router, err := foundryhttp.NewRouter(endpoint(t, "users.show", "/a"), endpoint(t, "users-show", "/b"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router}); err == nil {
		t.Fatal("camel-case collision accepted")
	}
	base, err := manifest.Build(t.Context(), manifest.Sources{})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := base.Snapshot()
	if err != nil || empty.HTTP == nil || len(empty.HTTP) != 0 {
		t.Fatal("empty operation list is not a JSON array", err)
	}
	for _, change := range []func(*manifest.Document){
		func(d *manifest.Document) { d.Version++ },
		func(d *manifest.Document) { d.Roots = []contract.TypeID{"missing"} },
		func(d *manifest.Document) { d.ErrorType = "string" },
		func(d *manifest.Document) { d.Errors[0].Status = 299 },
		func(d *manifest.Document) { d.Types = append(d.Types, d.Types[0]) },
	} {
		document, _ := base.Snapshot()
		change(&document)
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manifest.Decode(data); err == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	for _, data := range []string{`{"version":1,"version":1}`, `{"version":1,"unknown":true}`, `{"version":1,"types":"\ud800"}`} {
		if _, err := manifest.Decode([]byte(data)); err == nil {
			t.Fatal("ambiguous JSON accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manifest.Build(ctx, manifest.Sources{}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
	if _, err := (*manifest.Manifest)(nil).JSON(); err == nil {
		t.Fatal("nil manifest accepted")
	}
}

func TestManifestRejectsForgedTransportContracts(t *testing.T) {
	router, err := foundryhttp.NewRouter(endpoint(t, "sample", "/sample"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*manifest.Operation){
		"get body": func(op *manifest.Operation) {
			op.Body = &manifest.Payload{MediaType: "application/json", Type: "string"}
		},
		"trace":           func(op *manifest.Operation) { op.Route.Method = foundryhttp.TRACE },
		"file budget":     func(op *manifest.Operation) { op.FileTransferBytes = 1024 },
		"signed version":  func(op *manifest.Operation) { op.Route.SignedURL = &foundryhttp.SignedURLInfo{Version: "future"} },
		"query name":      func(op *manifest.Operation) { op.Query = []manifest.Parameter{{Name: "bad&key", Type: "string"}} },
		"bodyless status": func(op *manifest.Operation) { op.Status = 204 },
		"documentation": func(op *manifest.Operation) {
			op.Route.Documentation = &foundryhttp.RouteDocumentation{Summary: "two\nlines"}
		},
		"example media": func(op *manifest.Operation) {
			op.Response = &manifest.Payload{File: &foundryhttp.FileResponseInfo{MediaTypes: []foundryhttp.MediaType{"text/plain"}}, Example: json.RawMessage(`"text"`)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			document, err := source.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			change(&document.HTTP[0])
			data, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manifest.Decode(data); err == nil {
				t.Fatal("forged transport contract accepted")
			}
		})
	}
}

func FuzzManifestDecoder(f *testing.F) {
	valid, err := manifest.Build(context.Background(), manifest.Sources{})
	if err != nil {
		f.Fatal(err)
	}
	seed, err := valid.JSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	presentation, err := credentialManifest(f).JSON()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(presentation)
	f.Add([]byte(`{"version":1}`))
	f.Add([]byte(`{"version":2,"types":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := manifest.Decode(data)
		if err != nil {
			return
		}
		canonical, err := m.JSON()
		if err != nil {
			t.Fatal(err)
		}
		next, err := manifest.Decode(canonical)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := next.JSON()
		if !bytes.Equal(canonical, again) {
			t.Fatal("decoder is not idempotent")
		}
	})
}

func TestExtractFileConstraints(t *testing.T) {
	type form struct {
		Avatar foundryhttp.UploadedFile
	}
	avatarField := validation.DefineField("avatar", func(f form) foundryhttp.UploadedFile { return f.Avatar })
	rules := validation.Rules(
		avatarField,
		validation.FileMaxSize[foundryhttp.UploadedFile](1024),
		validation.FileContentTypes[foundryhttp.UploadedFile]("image/png", "text/plain"),
		validation.FileExtensions[foundryhttp.UploadedFile]("txt", "png"),
	)
	body := foundryhttp.MultipartDirectory(
		foundryhttp.DefineMultipart(
			foundryhttp.FilePart("avatar", func(f *form) *foundryhttp.UploadedFile { return &f.Avatar }),
		),
		t.TempDir(),
	)
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "avatar.upload", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/avatar"))
	endpoint := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(body), foundryhttp.JSONResponse(201, contract.StringJSON[string]())), rules)
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, form]) (string, error) {
		return "", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.HTTP) != 1 || doc.HTTP[0].Body == nil || len(doc.HTTP[0].Body.Parts) != 1 {
		t.Fatalf("unexpected operations: %+v", doc.HTTP)
	}
	part := doc.HTTP[0].Body.Parts[0]
	if !slices.Equal(part.ContentTypes, []string{"image/png", "text/plain"}) {
		t.Errorf("content types = %v, want [image/png, text/plain]", part.ContentTypes)
	}
	if !slices.Equal(part.Extensions, []string{"png", "txt"}) {
		t.Errorf("extensions = %v, want [png, txt]", part.Extensions)
	}
	if part.MaxBytes != 1024 {
		t.Errorf("max bytes = %d, want 1024", part.MaxBytes)
	}
}

func TestManifestBuildFrontendMessagesAndCollisions(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{{Key: "app.shared"}}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {"app.shared": {Text: "Shared"}}})
	if err != nil {
		t.Fatal(err)
	}

	frontendFS := fstest.MapFS{
		"frontend/en/auth.json": {
			Data: []byte(`{"auth.welcome": "Welcome", "auth.locked": {"$plural": {"one": "{{minutes}} min", "other": "{{minutes}} mins"}}}`),
		},
	}

	source, err := manifest.Build(t.Context(), manifest.Sources{Catalog: catalog, Frontend: frontendFS})
	if err != nil {
		t.Fatalf("unexpected build error: %v", err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Locales == nil || len(doc.Locales.FrontendMessages) != 2 {
		t.Fatalf("expected 2 frontend messages, got %+v", doc.Locales)
	}
	if doc.Locales.FrontendMessages[0].Key != "auth.locked" || doc.Locales.FrontendMessages[0].Plural != "minutes" {
		t.Errorf("unexpected frontend message 0: %+v", doc.Locales.FrontendMessages[0])
	}
	if doc.Locales.FrontendMessages[1].Key != "auth.welcome" {
		t.Errorf("unexpected frontend message 1: %+v", doc.Locales.FrontendMessages[1])
	}

	// Collision test: frontend declares a key that catalog already has
	collidingFS := fstest.MapFS{
		"en/app.json": {
			Data: []byte(`{"app.shared": "Collision"}`),
		},
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{Catalog: catalog, Frontend: collidingFS}); !errors.Is(err, fault.Duplicate) {
		t.Fatalf("expected fault.Duplicate for collision, got: %v", err)
	}
}

func TestManifestBuildPublicConfigValidationAndOrder(t *testing.T) {
	config := []manifest.PublicSetting{
		{Name: "appName", Env: "VITE_APP_NAME", Fallback: "Foundry", Kind: "string"},
		{Name: "locale", Env: "VITE_LOCALE", Kind: "locale"},
		{Name: "currency", Env: "VITE_CURRENCY", Fallback: "USD", Kind: "currency"},
	}

	source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: config})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.PublicConfig) != 3 {
		t.Fatalf("expected 3 public settings, got %d", len(doc.PublicConfig))
	}
	// Sorted by Env: VITE_APP_NAME, VITE_CURRENCY, VITE_LOCALE
	if doc.PublicConfig[0].Env != "VITE_APP_NAME" || doc.PublicConfig[1].Env != "VITE_CURRENCY" || doc.PublicConfig[2].Env != "VITE_LOCALE" {
		t.Errorf("unexpected public config order: %+v", doc.PublicConfig)
	}

	// Duplicate Env
	dupEnv := []manifest.PublicSetting{
		{Name: "a", Env: "VITE_SAME"},
		{Name: "b", Env: "VITE_SAME"},
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: dupEnv}); !errors.Is(err, fault.Duplicate) {
		t.Fatalf("expected fault.Duplicate on duplicate env, got: %v", err)
	}

	// Duplicate Name
	dupName := []manifest.PublicSetting{
		{Name: "same", Env: "VITE_A"},
		{Name: "same", Env: "VITE_B"},
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: dupName}); !errors.Is(err, fault.Duplicate) {
		t.Fatalf("expected fault.Duplicate on duplicate name, got: %v", err)
	}

	// The generated client writes the key as a property name.
	if _, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{{Name: "appName", Env: "VITE-APP-NAME"}}}); !errors.Is(err, fault.Invalid) {
		t.Fatalf("expected fault.Invalid on an env key that is not an identifier, got: %v", err)
	}
}

func TestManifestOptionalPublicConfig(t *testing.T) {
	for _, kind := range []manifest.PublicKind{manifest.PublicString, manifest.PublicBoolean, manifest.PublicNumber, manifest.PublicEnum, manifest.PublicLocale, manifest.PublicFormatLocale, manifest.PublicCurrency, manifest.PublicTimeZone} {
		t.Run(string(kind), func(t *testing.T) {
			setting := manifest.PublicSetting{Name: "setting", Env: "VITE_SETTING", Kind: kind, Optional: true}
			source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{setting}})
			if err != nil {
				t.Fatal(err)
			}
			data, err := source.JSON()
			if err != nil {
				t.Fatal(err)
			}
			restored, err := manifest.Decode(data)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := restored.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if len(doc.PublicConfig) != 1 || !doc.PublicConfig[0].Optional || doc.PublicConfig[0].Kind != kind {
				t.Fatal("manifest lost optional metadata")
			}
			for _, fallback := range []string{"fallback", " "} {
				setting.Fallback = fallback
				if _, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{setting}}); !errors.Is(err, fault.Invalid) {
					t.Fatalf("optional fallback accepted by Build: %v", err)
				}
				doc.PublicConfig[0] = setting
				data, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := manifest.Decode(data); !errors.Is(err, fault.Invalid) {
					t.Fatalf("optional fallback accepted by Decode: %v", err)
				}
			}
		})
	}
}

// Guide docs/guides/client-contracts.md: catalog leaves are strings or `$plural`
// leaves with known forms including `other`, under the Go rules. A frontend
// plural without `other` must fail the export, not only the browser's catalog
// loader.
func TestManifestBuildRejectsFrontendPluralWithoutOther(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{{Key: "app.shared"}}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {"app.shared": {Text: "Shared"}}})
	if err != nil {
		t.Fatal(err)
	}
	frontend := fstest.MapFS{
		"frontend/en/auth.json": {Data: []byte(`{"auth.locked": {"$plural": {"one": "{{count}} item"}}}`)},
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{Catalog: catalog, Frontend: frontend}); err == nil || !strings.Contains(err.Error(), "auth.locked") {
		t.Fatalf("a plural without other was exported: %v", err)
	}
}

// Guide docs/guides/client-contracts.md: catalog leaves are strings or `$plural`
// leaves with known forms including `other`, under the Go rules. A misspelled
// form beside a valid `other` passes Go discovery but the browser loader rejects
// it, so the export must reject it with the key named.
func TestManifestBuildRejectsFrontendPluralWithUnknownForm(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{{Key: "app.shared"}}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {"app.shared": {Text: "Shared"}}})
	if err != nil {
		t.Fatal(err)
	}
	frontend := fstest.MapFS{
		"frontend/en/auth.json": {Data: []byte(`{"auth.locked": {"$plural": {"ones": "{{count}} item", "other": "{{count}} items"}}}`)},
	}
	if _, err := manifest.Build(t.Context(), manifest.Sources{Catalog: catalog, Frontend: frontend}); err == nil || !strings.Contains(err.Error(), "auth.locked") {
		t.Fatalf("a plural with the unknown form %q was exported: %v", "ones", err)
	}
}

func TestManifestExampleBoundIgnoresTheIndentedEncoding(t *testing.T) {
	// The compact encoding is about 41 KiB; the written manifest indents the
	// list, which takes it beyond MaxExampleBytes.
	labels := contract.DefineJSONField[[]string](contract.Schema{Root: "test.Labels", Types: []contract.Type{{ID: "test.Labels", Kind: contract.ArrayKind, Element: "test.Label"}, {ID: "test.Label", Kind: contract.StringKind}}})
	d := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "labels.list", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath("/labels")), foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, labels))
	d = foundryhttp.ResponseExample(d, slices.Repeat([]string{"abcd"}, 6000))
	router, err := foundryhttp.NewRouter(d.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) ([]string, error) {
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	data, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Decode(data); err != nil {
		t.Fatal("a written manifest was refused:", err)
	}
	if _, err := source.Project(manifest.Selection{Routes: []foundryhttp.RouteID{"labels.list"}}); err != nil {
		t.Fatal("a built manifest cannot be projected:", err)
	}
}
