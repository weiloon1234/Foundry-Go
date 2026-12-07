package typescript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/validation"
)

func TestTableOperationsDoNotBorrowAnotherTableEndpoint(t *testing.T) {
	r := renderer{document: manifest.Document{HTTP: []manifest.Operation{
		{Name: "reportsMembersQuery", Route: foundryhttp.RouteInfo{ID: "reports.members.query"}, Body: &manifest.Payload{Type: "request"}},
		{Name: "otherReportsOrdersQuery", Route: foundryhttp.RouteInfo{ID: "other.reports.orders.query"}, Body: &manifest.Payload{Type: "request"}},
	}}}
	binding := r.tableBindings()["reports.orders"]
	if binding != (tableOperations{}) {
		t.Fatalf("orders borrowed another table endpoint: %+v", binding)
	}
}

func TestPublicConfigRejectsInvalidUnionFallback(t *testing.T) {
	for _, fallback := range []string{"", "other"} {
		t.Run("fallback="+fallback, func(t *testing.T) {
			source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{{Name: "mode", Env: "VITE_MODE", Kind: manifest.PublicEnum, EnumCases: []string{"live"}, Fallback: fallback}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = Render(source); err == nil {
				t.Fatal("invalid enum fallback emitted under a literal union")
			}
		})
	}
}

func TestPublicConfigNumericFallbackParity(t *testing.T) {
	cases := []struct {
		Value  string  `json:"value"`
		Valid  bool    `json:"valid"`
		Number float64 `json:"number"`
	}{
		{Value: "0x10", Valid: true, Number: 16},
		{Value: "0x1p2"},
		{Value: "0Xff", Valid: true, Number: 255},
		{Value: "0b101", Valid: true, Number: 5},
		{Value: "0B11", Valid: true, Number: 3},
		{Value: "0o10", Valid: true, Number: 8},
		{Value: "0O17", Valid: true, Number: 15},
		{Value: "0x10000000000000000", Valid: true, Number: 18446744073709551616},
		{Value: "0", Valid: true},
		{Value: "-0", Valid: true},
		{Value: "-12.5", Valid: true, Number: -12.5},
		{Value: "+.5", Valid: true, Number: .5},
		{Value: "1.", Valid: true, Number: 1},
		{Value: "01", Valid: true, Number: 1},
		{Value: "1e2", Valid: true, Number: 100},
		{Value: "1E-2", Valid: true, Number: .01},
		{Value: "1e-999", Valid: true},
		{Value: "1_000"},
		{Value: "0x1_0"},
		{Value: "+0x10"},
		{Value: "-0x10"},
		{Value: "0x"},
		{Value: "0b2"},
		{Value: "0o8"},
		{Value: "1e"},
		{Value: "NaN"},
		{Value: "Infinity"},
		{Value: "1e999"},
		{Value: "0x" + strings.Repeat("f", 256)},
	}
	settings := []manifest.PublicSetting{{Name: "number", Env: "VITE_NUMBER", Kind: manifest.PublicNumber, Fallback: "1"}}
	for i, test := range cases {
		t.Run(test.Value, func(t *testing.T) {
			setting := manifest.PublicSetting{Name: "number", Env: "VITE_NUMBER", Kind: manifest.PublicNumber, Fallback: test.Value}
			source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{setting}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = Render(source)
			if (err == nil) != test.Valid {
				t.Fatalf("fallback %q: Render error = %v, want valid = %v", test.Value, err, test.Valid)
			}
		})
		if test.Valid {
			settings = append(settings, manifest.PublicSetting{Name: fmt.Sprintf("number%d", i), Env: fmt.Sprintf("VITE_NUMBER_%d", i), Kind: manifest.PublicNumber, Fallback: test.Value})
		}
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: settings})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	runReleaseTypeScript(t, output, `
const cases = `+string(data)+`;
const defaults = sdk.decodePublicEnv({});
for (const [i, test] of cases.entries()) {
  assert.equal(sdk.publicEnvSchema.VITE_NUMBER.isValid(test.value), test.valid, test.value);
  assert.equal(sdk.isValidPublicValue("VITE_NUMBER", test.value), test.valid, test.value);
  assert.equal(sdk.findPublicEnvProblems({VITE_NUMBER: test.value}, "VITE_").length, test.valid ? 0 : 1, test.value);
  if (test.valid) {
    const expected = test.value === "-0" ? -0 : test.number;
    assert.equal(defaults["number" + i], expected, test.value);
    assert.equal(sdk.decodePublicEnv({VITE_NUMBER: test.value}).number, expected, test.value);
  } else {
    assert.throws(() => sdk.decodePublicEnv({VITE_NUMBER: test.value}), /VITE_NUMBER is invalid/, test.value);
  }
}
assert.equal(sdk.decodePublicEnv({VITE_NUMBER: ""}).number, 1);
assert.equal(sdk.decodePublicEnv({VITE_NUMBER: "  "}).number, 1);
assert.equal(sdk.decodePublicEnv({VITE_NUMBER: " 0x10 "}).number, 16);
assert.equal(Object.is(sdk.decodePublicEnv({VITE_NUMBER: "-0"}).number, -0), true);
`)
}

func TestPublicConfigLocaleMatchesCatalog(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{Locales: locales, PublicConfig: []manifest.PublicSetting{{Name: "locale", Env: "VITE_LOCALE", Kind: manifest.PublicLocale, Fallback: "en"}}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	document.Locales = &manifest.Locales{Default: locales.Default(), Supported: locales.Locales()}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	source, err = manifest.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	runReleaseTypeScript(t, output, `assert.equal(sdk.isValidPublicValue("VITE_LOCALE", "de"), false); assert.throws(() => sdk.decodePublicEnv({VITE_LOCALE:"de"})); assert.equal(sdk.decodePublicEnv({}).locale,"en"); assert.equal(sdk.decodePublicEnv({VITE_LOCALE:"ms"}).locale,"ms");`)
}

func TestPublicConfigOptionalValues(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	settings := []manifest.PublicSetting{
		{Name: "text", Env: "VITE_TEXT", Kind: manifest.PublicString, Optional: true, MaxLength: 4},
		{Name: "enabled", Env: "VITE_ENABLED", Kind: manifest.PublicBoolean, Optional: true},
		{Name: "number", Env: "VITE_NUMBER", Kind: manifest.PublicNumber, Optional: true},
		{Name: "mode", Env: "VITE_MODE", Kind: manifest.PublicEnum, Optional: true, EnumCases: []string{"live", "test"}},
		{Name: "locale", Env: "VITE_LOCALE", Kind: manifest.PublicLocale, Optional: true},
		{Name: "formatLocale", Env: "VITE_FORMAT_LOCALE", Kind: manifest.PublicFormatLocale, Optional: true},
		{Name: "currency", Env: "VITE_CURRENCY", Kind: manifest.PublicCurrency, Optional: true},
		{Name: "timeZone", Env: "VITE_TIME_ZONE", Kind: manifest.PublicTimeZone, Optional: true},
		{Name: "required", Env: "VITE_REQUIRED", Kind: manifest.PublicString, Fallback: "default"},
		{Name: "requiredFormatLocale", Env: "VITE_REQUIRED_FORMAT_LOCALE", Kind: manifest.PublicFormatLocale, Fallback: "en-MY"},
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{Catalog: catalog, PublicConfig: settings})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	output = append(output, []byte(`
type Equal<A, B> = (<T>() => T extends A ? 1 : 2) extends (<T>() => T extends B ? 1 : 2) ? true : false;
type Assert<T extends true> = T;
type OptionalPublicConfigTypes = [
  Assert<Equal<PublicEnv["text"], string | undefined>>,
  Assert<Equal<PublicEnv["enabled"], boolean | undefined>>,
  Assert<Equal<PublicEnv["number"], number | undefined>>,
  Assert<Equal<PublicEnv["mode"], "live" | "test" | undefined>>,
  Assert<Equal<PublicEnv["locale"], Locale | undefined>>,
  Assert<Equal<PublicEnv["formatLocale"], string | undefined>>,
  Assert<Equal<PublicEnv["currency"], string | undefined>>,
  Assert<Equal<PublicEnv["timeZone"], string | undefined>>,
  Assert<Equal<PublicEnv["requiredFormatLocale"], string>>,
  Assert<Equal<PublicEnv["required"], string>>
];
`)...)
	runReleaseTypeScript(t, output, `
const cases = [
  ["VITE_TEXT", "text", " ok ", "ok", "private-invalid-text"],
  ["VITE_ENABLED", "enabled", " false ", false, "private-invalid-boolean"],
  ["VITE_NUMBER", "number", " 0 ", 0, "private-invalid-number"],
  ["VITE_MODE", "mode", " live ", "live", "private-invalid-mode"],
  ["VITE_LOCALE", "locale", " ms ", "ms", "de"],
  ["VITE_FORMAT_LOCALE", "formatLocale", " en-MY ", "en-MY", "en_MY"],
  ["VITE_CURRENCY", "currency", " USD ", "USD", "private-invalid-currency"],
  ["VITE_TIME_ZONE", "timeZone", " UTC ", "UTC", "private-invalid-zone"],
];
for (const [key, name, raw, expected, invalid] of cases) {
  for (const env of [{}, {[key]: undefined}, {[key]: ""}, {[key]: " \t\n"}]) {
    const decoded = sdk.decodePublicEnv(env);
    assert.equal(decoded[name], undefined, key);
    assert.equal(Object.hasOwn(decoded, name), true);
    assert.equal(Object.isFrozen(decoded), true);
    assert.equal(decoded.required, "default");
    assert.equal(decoded.requiredFormatLocale, "en-MY");
  }
  assert.equal(sdk.decodePublicEnv({[key]: raw})[name], expected, key);
  assert.deepEqual(sdk.findPublicEnvProblems({[key]: ""}, "VITE_"), []);
  assert.equal(sdk.findPublicEnvProblems({[key]: undefined}, "VITE_").length, 1);
  assert.equal(sdk.findPublicEnvProblems({[key]: invalid}, "VITE_").length, 1);
  assert.throws(() => sdk.decodePublicEnv({[key]: invalid}), error => {
    assert.match(error.message, new RegExp(key + " is invalid"));
    assert.equal(error.message.includes(invalid), false);
    return true;
  });
}
assert.equal(sdk.decodePublicEnv({VITE_ENABLED: "0"}).enabled, false);
assert.equal(sdk.decodePublicEnv({VITE_ENABLED: "1"}).enabled, true);
assert.equal(sdk.decodePublicEnv({VITE_ENABLED: "true"}).enabled, true);
assert.equal(sdk.decodePublicEnv({VITE_NUMBER: "0x10"}).number, 16);
assert.equal(sdk.decodePublicEnv({VITE_REQUIRED: " "}).required, "default");
assert.equal(sdk.decodePublicEnv({VITE_REQUIRED: " supplied "}).required, "supplied");
`)
}

func TestPublicConfigOptionalEnumRequiresCases(t *testing.T) {
	source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{{Name: "mode", Env: "VITE_MODE", Kind: manifest.PublicEnum, Optional: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Render(source); !errors.Is(err, fault.Invalid) {
		t.Fatalf("optional enum without cases emitted: %v", err)
	}
}

func TestExtensionOnlyUploadAcceptHint(t *testing.T) {
	type form struct{ Document foundryhttp.UploadedFile }
	field := validation.DefineField("document", func(f form) foundryhttp.UploadedFile { return f.Document })
	body := foundryhttp.MultipartDirectory(foundryhttp.DefineMultipart(foundryhttp.FilePart("document", func(f *form) *foundryhttp.UploadedFile { return &f.Document })), t.TempDir())
	endpoint := foundryhttp.ValidateBody(foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "upload", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/upload")), foundryhttp.EmptyQuery(), foundryhttp.MultipartBody(body), foundryhttp.JSONResponse(200, contract.StringJSON[string]())), validation.Rules(field, validation.FileExtensions[foundryhttp.UploadedFile]("csv")))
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
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	runReleaseTypeScript(t, output, `assert.equal(sdk.operation("upload").field("body", "document").limits.accept,".csv");`)
}

func runReleaseTypeScript(t *testing.T, source []byte, assertions string) {
	t.Helper()
	node, compiler := os.Getenv("FOUNDRY_TEST_NODE"), os.Getenv("FOUNDRY_TEST_TYPESCRIPT")
	if node == "" || compiler == "" {
		t.Skip("set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT")
	}
	runReleaseTypeScriptFiles(t, node, compiler, map[string][]byte{"input.ts": source}, assertions)
}

func runReleaseTypeScriptFiles(t *testing.T, node, compiler string, sources map[string][]byte, assertions string) {
	t.Helper()
	dir := t.TempDir()
	input := filepath.Join(dir, "input.ts")
	for name, source := range sources {
		if err := os.WriteFile(filepath.Join(dir, name), source, 0600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"type":"module"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, compiler, "--target", "ES2022", "--module", "NodeNext", "--moduleResolution", "NodeNext", "--lib", "ES2022,DOM,DOM.Iterable", "--strict", "--exactOptionalPropertyTypes", "--noUncheckedIndexedAccess", "--outDir", filepath.Join(dir, "dist"), input)
	command.WaitDelay = time.Second
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("strict generated TypeScript: %v\n%s", err, output)
	}
	script := `import assert from "node:assert/strict"; import {pathToFileURL} from "node:url"; const sdk=await import(pathToFileURL(process.argv[1])); ` + assertions
	command = exec.CommandContext(ctx, node, "--input-type=module", "-e", script, filepath.Join(dir, "dist", "input.js"))
	command.WaitDelay = time.Second
	if output, err := command.CombinedOutput(); err != nil {
		text := string(output)
		if len(text) > 5000 {
			text = text[len(text)-5000:]
		}
		t.Fatalf("generated runtime: %v\n%s", err, text)
	}
}

func TestTableOperationBindingsUseOnlyExplicitMetadata(t *testing.T) {
	r := renderer{document: manifest.Document{HTTP: []manifest.Operation{
		{Name: "unrelatedName", Route: foundryhttp.RouteInfo{ID: "scope.anything"}, TableOperation: &contract.TableOperationBinding{Table: "members", Kind: contract.TableQuery}},
		{Name: "ticket", TableOperation: &contract.TableOperationBinding{Table: "members", Kind: contract.TableTicketExport}},
		{Name: "file", TableOperation: &contract.TableOperationBinding{Table: "orders", Kind: contract.TableFileExport}},
		{Name: "download", TableOperation: &contract.TableOperationBinding{Table: "members", Kind: contract.TableDownload}},
		{Name: "old", Route: foundryhttp.RouteInfo{ID: "orders.query"}},
	}}}
	bindings := r.tableBindings()
	if bindings["members"] != (tableOperations{query: "unrelatedName", export: "ticket", download: "download", exportKind: "ticket"}) || bindings["orders"] != (tableOperations{export: "file", exportKind: "file"}) {
		t.Fatal(bindings)
	}
}

func TestPublicConfigFormatLocaleFallback(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{"en-MY", true},
		{"zh-Hant-TW", true},
		{"de-DE-u-nu-latn", true},
		{"", false},
		{"en_MY", false},
		{"en--MY", false},
		{"en-my", false},
		{" en-MY", false},
	} {
		t.Run(test.value, func(t *testing.T) {
			source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{
				{Name: "formatLocale", Env: "VITE_FORMAT_LOCALE", Kind: manifest.PublicFormatLocale, Fallback: test.value},
			}})
			if err != nil {
				t.Fatal(err)
			}
			output, err := Render(source)
			if (err == nil) != test.valid {
				t.Fatalf("fallback %q: Render error = %v, want valid = %v", test.value, err, test.valid)
			}
			if test.valid && !strings.Contains(string(output), "readonly formatLocale: string;") {
				t.Fatal("formatting locale must have string type")
			}
		})
	}
}

func TestManifestRefusesPublicConfigNameNeedingQuotes(t *testing.T) {
	_, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{
		{Name: "display-name", Env: "VITE_DISPLAY_NAME", Fallback: "Foundry", Kind: "string"},
	}})
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "display-name") {
		t.Fatalf("manifest did not reject the public setting by name: %v", err)
	}
}

func TestPublicConfigAcceptsUnicodeSDKIdentifier(t *testing.T) {
	source, err := manifest.Build(t.Context(), manifest.Sources{PublicConfig: []manifest.PublicSetting{
		{Name: "displayCafé", Env: "VITE_DISPLAY_CAFE", Fallback: "Foundry", Kind: "string"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	runReleaseTypeScript(t, output, `assert.equal(sdk.decodePublicEnv({}).displayCafé, "Foundry");`)
}

type RequestOnlyBody struct {
	State RegistryErrorState `json:"state"`
}

// Audit 4 claim 10. client-contracts.md:472: "`decodeReceived(type, input)`
// applies tolerant decoding to a standalone value". Its declared result type
// must therefore admit UnknownEnumValue wherever the runtime can return one,
// including for a schema only a request body uses.
func TestDecodeReceivedTypeAdmitsUnknownEnumForRequestOnlySchema(t *testing.T) {
	mode := contract.DefineJSON[RequestOnlyBody](contract.Schema{Root: "github.com/weiloon1234/Foundry-Go/typescript.RequestOnlyBody", Types: []contract.Type{
		{ID: "github.com/weiloon1234/Foundry-Go/typescript.RequestOnlyBody", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "state", Type: "req.State", Required: true}}},
		{ID: "req.State", Kind: contract.StringKind, Cases: []json.RawMessage{json.RawMessage(`"active"`)}},
	}})
	endpoint := foundryhttp.DefineEndpoint(
		foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "modes.set", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/modes")),
		foundryhttp.EmptyQuery(), foundryhttp.JSONBody(mode), foundryhttp.JSONResponse(200, contract.StringJSON[string]()),
	)
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, RequestOnlyBody]) (string, error) {
		return "", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	output = append(output, []byte(`
const standalone = decodeReceived("req.State", '"future"');
type StandaloneAdmitsUnknown = UnknownEnumValue extends typeof standalone ? true : false;
export const standaloneAdmitsUnknown: StandaloneAdmitsUnknown = true;
`)...)
	runReleaseTypeScript(t, output, `assert.ok(sdk.decodeReceived("req.State", '"future"') instanceof sdk.UnknownEnumValue);`)
}

// Audit 4 claim 17. The generated signature of a HEAD event stream is
// Promise<void> (render.go:1053): the caller never receives a response to
// close, so the SDK must release the response itself and return undefined.
func TestHeadEventStreamReleasesItsResponseAndReturnsVoid(t *testing.T) {
	endpoint := foundryhttp.DefineEndpoint(
		foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "items.probe", Method: foundryhttp.HEAD, Access: foundryhttp.Public}, foundryhttp.StaticPath("/events")),
		foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EventStreamResponse(contract.StringJSON[string]()),
	)
	router, err := foundryhttp.NewRouter(endpoint.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.Events[string], error) {
		return foundryhttp.EventsFrom(func(context.Context, *foundryhttp.EventSink[string]) error { return nil }), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	runReleaseTypeScript(t, output, `
let closes = 0;
const client = sdk.createClient(async () => ({ status: 200, headers: { "content-type": "text/event-stream" }, body: "", close: () => { closes++; } }));
const result = await client.itemsProbe({});
assert.equal(result, undefined, "a Promise<void> operation returned a value the caller cannot close");
assert.equal(closes, 1, "the response was not released: closes=" + closes);
`)
}
