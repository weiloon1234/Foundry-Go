package clientcontracts_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"foundry.test/consumer/clientcontracts"
	"foundry.test/consumer/devicesocket"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

func fixture(t *testing.T) clientcontracts.Fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("client download"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	result, err := clientcontracts.NewFixture(t.Context(), root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestConsumerClientManifestKeepsRealFeatureBoundaries(t *testing.T) {
	f := fixture(t)
	source, err := f.Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("must-not-be-exported")) || bytes.Contains(data, []byte(`"Private"`)) {
		t.Fatal("authentication model became public schema")
	}
	document, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if document.Version != manifest.Version || len(document.HTTP) != 29 || document.Realtime == nil || len(document.Realtime.Channels) != 3 || document.Locales == nil || len(document.Enums) != 1 || len(document.Permissions) != 1 {
		t.Fatal("registered metadata missing")
	}
	if len(document.Tables) != 2 || document.Tables[0].ID != "reports.members" || !document.Tables[0].Exports || document.Tables[1].ID != "reports.numeric_levels" || !document.Tables[1].Exports || len(document.Notifications) != 1 || len(document.Notifications[0].Channels) != 1 || document.Notifications[0].Channels[0].Payload != "foundry.test/consumer/clientcontracts.Member" {
		t.Fatal("table or rendered notification metadata missing")
	}
	var account, page bool
	securedPages := 0
	for _, op := range document.HTTP {
		switch op.Name {
		case "accountShow":
			account = true
			if op.Route.Authentication == nil || op.Route.Authentication.Credential.Name != "fixture_session" || len(op.Route.Authentication.AnyOf) != 2 || op.Route.Authentication.RequiredPermissions != nil {
				t.Fatal("credential/permission metadata missing")
			}
		case "membersSecure", "membersSecureSimple", "membersSecureCursor":
			securedPages++
			if op.Route.Authentication == nil || op.Route.Authentication.Credential.Name != "fixture_session" || len(op.Route.Authentication.RequiredPermissions) != 1 {
				t.Fatal("pagination did not export its actual guard binding")
			}
		case "membersIndex":
			page = true
			defaults := map[string]string{}
			for _, p := range op.Query {
				if text, set := p.DefaultURL.Get(); set {
					defaults[p.Name] = text
				}
			}
			if defaults["page"] != "1" || defaults["per_page"] != "20" || op.Validation == nil {
				t.Fatal("pagination metadata changed")
			}
		}
	}
	if !account || !page || securedPages != 3 {
		t.Fatal("missing actual endpoints")
	}
	openAPI, err := openapi.Render(source, openapi.Options{Title: "Consumer", APIVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Paths map[string]struct {
			Get struct {
				Security []map[string][]string `json:"security"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPI, &exported); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/members/secure", "/members/secure-simple", "/members/secure-cursor"} {
		if len(exported.Paths[path].Get.Security) != 1 {
			t.Fatal("missing OpenAPI page security", path)
		}
	}
	if _, err := typescript.Render(source); err != nil {
		t.Fatal(err)
	}
	copy, err := manifest.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := copy.JSON()
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("serialized manifest changed", err)
	}
}

func TestTypeScriptClientAgainstRealHTTPAndWebSocket(t *testing.T) {
	t.Parallel()
	t.Run("reporting", checkReportingClient)
	t.Run("table_bindings", checkTableBindingsClient)
	testkit.TrackExternalInputs(t)
	node, compiler := os.Getenv("FOUNDRY_TEST_NODE"), os.Getenv("FOUNDRY_TEST_TYPESCRIPT")
	if node == "" || compiler == "" {
		if os.Getenv("FOUNDRY_TEST_TYPESCRIPT_REQUIRED") == "1" {
			t.Fatal("set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT to existing native executables/compiler JS")
		}
		t.Skip("TypeScript acceptance requires the selected native Node and compiler")
	}
	for _, path := range []string{node, compiler} {
		if !filepath.IsAbs(path) {
			t.Fatal("TypeScript tool paths must be absolute")
		}
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			t.Fatal("TypeScript tool is unavailable", err)
		}
	}
	f := fixture(t)
	source, err := f.Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	workerDir := filepath.Join(dir, "workers")
	if err := os.Mkdir(workerDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := devicesocket.Export(t.Context(), workerDir); err != nil {
		t.Fatal(err)
	}
	budgetHandler := memberErrorBudgetClients(t, dir)
	strictRouter, strictSource := clientcontracts.ErrorShapeClientFixture(t)
	strictDir := filepath.Join(dir, "strict")
	if err := os.Mkdir(strictDir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := typescript.Generate(t.Context(), strictSource, typescript.Options{
		Dir: strictDir, OpenAPI: openapi.Options{Title: "Requests", APIVersion: "1"},
		Surfaces: []typescript.Surface{
			{Name: "services", Routes: []foundryhttp.RouteID{"service", "alternate"}},
			{Name: "queue", Routes: []foundryhttp.RouteID{"queues"}},
			{Name: "members", Routes: []foundryhttp.RouteID{"members"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	inline, err := typescript.Render(strictSource)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(strictDir, "inline.ts"), inline, 0600); err != nil {
		t.Fatal(err)
	}
	options := typescript.Options{Dir: dir, OpenAPI: openapi.Options{Title: "Consumer", APIVersion: "1"}, Surfaces: clientcontracts.PortalSurfaces}
	if _, err := clientcontracts.Export(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	options.Check = true
	if _, err := clientcontracts.Export(t.Context(), source, options); err != nil {
		t.Fatal(err)
	}
	// A prior contract omits the newer empty endpoint and wrapped union variant.
	// Existing operations remain usable; an unknown union variant is rejected.
	previous, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	kept := previous.HTTP[:0]
	for _, operation := range previous.HTTP {
		if operation.Name != "empty" {
			kept = append(kept, operation)
		}
	}
	previous.HTTP = kept
	for i := range previous.Types {
		typ := &previous.Types[i]
		if typ.ID != "foundry.test/consumer/unions.PaymentMethod" {
			continue
		}
		variants := typ.Variants[:0]
		for _, variant := range typ.Variants {
			if variant.Tag != "wrapped" {
				variants = append(variants, variant)
			}
		}
		typ.Variants = variants
	}
	previousJSON, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	previousManifest, err := manifest.Decode(previousJSON)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := typescript.Render(previousManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "legacy.ts"), legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "older-errors.ts"), olderErrorClient(t, source), 0600); err != nil {
		t.Fatal(err)
	}
	// The runtime must also compile for applications without streaming routes;
	// their generated response union has no FileResult/EventStreamResult member.
	kept = previous.HTTP[:0]
	for _, operation := range previous.HTTP {
		if operation.Response == nil || operation.Response.File == nil && operation.Response.MediaType != "text/event-stream" {
			kept = append(kept, operation)
		}
	}
	previous.HTTP = kept
	nonStreamingJSON, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	nonStreamingManifest, err := manifest.Decode(nonStreamingJSON)
	if err != nil {
		t.Fatal(err)
	}
	nonStreaming, err := typescript.Render(nonStreamingManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "non_streaming.ts"), nonStreaming, 0600); err != nil {
		t.Fatal(err)
	}
	inputData, err := os.ReadFile("typescript-inputs.json")
	if err != nil {
		t.Fatal(err)
	}
	var compilerInputs []string
	if err := json.Unmarshal(inputData, &compilerInputs); err != nil {
		t.Fatal(err)
	}
	for _, name := range compilerInputs {
		if filepath.Base(name) != name || !strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".d.ts") {
			t.Fatalf("invalid TypeScript compiler input %q", name)
		}
	}
	for _, name := range append(compilerInputs, "request-headers.mjs", "error-details.mjs", "error-shape.mjs", "runtime.mjs", "quoted-number-cases.json", "surfaces.mjs", "messages.mjs", "portal-session.mjs", "token-session.mjs", "browser-storage.mjs", "cookie-refresh.mjs", "authenticated-transport.mjs", "fetch-transport.mjs", "upload-progress.mjs", "audit4-claims.mjs") {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"type":"module"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// verbatimModuleSyntax and isolatedModules match bundler-oriented projects:
	// entries import runtime types with type-only imports and re-exports.
	config := map[string]any{"compilerOptions": map[string]any{"target": "ES2022", "module": "NodeNext", "moduleResolution": "NodeNext", "lib": []string{"ES2022", "DOM", "DOM.Iterable"}, "strict": true, "exactOptionalPropertyTypes": true, "noUncheckedIndexedAccess": true, "verbatimModuleSyntax": true, "isolatedModules": true, "noEmitOnError": true, "outDir": "dist"}, "include": []string{"*.ts"}}
	settings, _ := json.Marshal(config)
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, name string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, node, args...)
		command.Dir = dir
		command.WaitDelay = time.Second
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, output)
		}
		t.Logf("%s: %s", name, strings.TrimSpace(string(output)))
	}
	run(t, "strict TypeScript and negative contracts", compiler, "--project", filepath.Join(dir, "tsconfig.json"))
	// These node processes need no server and share only read-only inputs.
	offline := t.Run("offline_runtime", func(t *testing.T) {
		t.Run("fetch-transport", func(t *testing.T) {
			t.Parallel()
			run(t, "Fetch transport runtime behavior", filepath.Join(dir, "fetch-transport.mjs"), filepath.Join(dir, "dist", "contracts_foundry.gen.js"), filepath.Join(dir, "dist", "legacy.js"), filepath.Join(dir, "dist", "contracts_browser_foundry.gen.js"))
		})
		for _, name := range []string{"token-session", "cookie-refresh", "authenticated-transport", "portal-session", "upload-progress"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				run(t, name+" runtime behavior", filepath.Join(dir, name+".mjs"), filepath.Join(dir, "dist", "contracts_runtime_auth_foundry.gen.js"), filepath.Join(dir, "dist", "contracts_foundry.gen.js"), filepath.Join(dir, "dist", "contracts_browser_foundry.gen.js"))
			})
		}
	})
	if !offline {
		t.FailNow()
	}
	// Audit 4 regression claims run last and report independently: each failing
	// claim is an error, not a reason to skip the rest of this acceptance.
	t.Run("audit4_client_claims", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, node, filepath.Join(dir, "audit4-claims.mjs"), filepath.Join(dir, "dist", "contracts_runtime_auth_foundry.gen.js"), filepath.Join(dir, "dist", "contracts_foundry.gen.js"))
		command.Dir = dir
		command.WaitDelay = time.Second
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("audit 4 client claims: %v\n%s", err, output)
		}
	})
	hub, err := websocket.New(f.Registry, f.Authentication, f.Config)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	origin := foundryhttp.Origin("http://" + server.Listener.Addr().String())
	// Signed routes verify against the admitted public origin.
	routes, err := foundryhttp.ApplyMiddleware(f.Router, foundryhttp.PublicURLs(foundryhttp.PublicURLConfig{AllowedOrigins: []foundryhttp.Origin{origin}}))
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/", routes)
	mux.Handle("/strict/", http.StripPrefix("/strict", strictRouter))
	mux.Handle("/details-budget/", http.StripPrefix("/details-budget", budgetHandler))
	mux.Handle("/ws", hub)
	mux.HandleFunc("/notice", func(w http.ResponseWriter, r *http.Request) {
		if _, err := websocket.Publish(r.Context(), hub, clientcontracts.Notices, 7, clientcontracts.NoticesChanged, "changed"); err != nil {
			http.Error(w, "not published", http.StatusInternalServerError)
		}
	})
	// Native Node WebSocket has no browser cookie jar. This loopback-only test
	// endpoint supplies a fixed fixture credential before the real auth adapter.
	mux.Handle("/ws-auth", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "fixture_session", Value: "fixture-only"})
		hub.ServeHTTP(w, r)
	}))
	server.Start()
	links, err := f.Links(t.Context(), origin)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := json.Marshal(links)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := hub.Stop(ctx); err != nil {
			t.Error(err)
		}
		server.Close()
	})
	run(t, "real HTTP/WebSocket and adversarial codec contracts", filepath.Join(dir, "runtime.mjs"), filepath.Join(dir, "dist", "contracts_foundry.gen.js"), server.URL, filepath.Join(dir, "dist", "legacy.js"), string(signed))
	run(t, "typed request headers", filepath.Join(dir, "request-headers.mjs"), filepath.Join(dir, "dist", "contracts_foundry.gen.js"), server.URL)
	entries := make([]string, 0, 3)
	for _, name := range []string{"contracts", "contracts_members", "contracts_live"} {
		entries = append(entries, filepath.Join(dir, "dist", name+"_foundry.gen.js"))
	}
	run(t, "surface clients against real HTTP/WebSocket", append(append([]string{filepath.Join(dir, "surfaces.mjs")}, entries...), server.URL)...)
	run(t, "catalog translations and message formatting", filepath.Join(dir, "messages.mjs"), entries[0], entries[1])
	run(t, "typed error details against real HTTP", filepath.Join(dir, "error-details.mjs"), entries[0], entries[1], filepath.Join(dir, "dist", "older-errors.js"), filepath.Join(dir, "dist", "error-details.js"), server.URL)
	run(t, "strict error presentations", filepath.Join(dir, "error-shape.mjs"), server.URL+"/strict")
	bundles(t, node, compiler, dir)
}

// bundles minifies application entry points with the development esbuild
// beside the TypeScript compiler. Runtime features an application does not
// import are dropped, and a surface bundle is smaller than the full SDK's.
func bundles(t *testing.T, node, compiler, dir string) {
	t.Helper()
	esbuild := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(compiler))), "esbuild", "bin", "esbuild")
	if _, err := os.Stat(esbuild); err != nil {
		if os.Getenv("FOUNDRY_TEST_TYPESCRIPT_REQUIRED") == "1" {
			t.Fatal("bundle acceptance requires the development esbuild beside the TypeScript compiler")
		}
		t.Skip("development esbuild is not installed")
	}
	apps := map[string]string{
		"full_http":     `import { createClient } from "../contracts_foundry.gen.js"; console.log(createClient);`,
		"members_http":  `import { createClient } from "../contracts_members_foundry.gen.js"; console.log(createClient);`,
		"members_forms": `import { createClient, fieldBinder, operation } from "../contracts_members_foundry.gen.js"; console.log(createClient, fieldBinder, operation);`,
		"live_realtime": `import { createClient, createRealtime } from "../contracts_live_foundry.gen.js"; console.log(createClient, createRealtime);`,
		"live_page":     `import { createRealtime, openRealtimeSocket, shareRealtime } from "../contracts_live_foundry.gen.js"; console.log(createRealtime, openRealtimeSocket, shareRealtime);`,
		"full_all":      `import { createClient, createRealtime, fieldBinder, operation } from "../contracts_foundry.gen.js"; console.log(createClient, createRealtime, fieldBinder, operation);`,
		"locales_only":  `import { catalogLocales } from "../contracts_members_foundry.gen.js"; console.log(catalogLocales);`,
		"metadata":      `import { contractMetadata } from "../contracts_members_foundry.gen.js"; console.log(contractMetadata());`,
	}
	if err := os.Mkdir(filepath.Join(dir, "apps"), 0700); err != nil {
		t.Fatal(err)
	}
	inputs := make([]string, 0, len(apps))
	for name, source := range apps {
		input := filepath.Join(dir, "apps", name+".ts")
		if err := os.WriteFile(input, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, input)
	}
	// One process builds every entry; without code splitting each is still
	// bundled on its own.
	outdir := filepath.Join(dir, "apps", "out")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	args := append(append([]string{esbuild}, inputs...), "--bundle", "--minify", "--format=esm", "--platform=browser", "--target=es2022", "--log-level=error", "--outdir="+outdir)
	command := exec.CommandContext(ctx, node, args...)
	command.WaitDelay = time.Second
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("esbuild: %v\n%s", err, result)
	}
	sizes := make(map[string][2]int, len(apps))
	contents := make(map[string]string, len(apps))
	for name := range apps {
		data, err := os.ReadFile(filepath.Join(outdir, name+".js"))
		if err != nil {
			t.Fatal(err)
		}
		var compressed bytes.Buffer
		writer, _ := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
		_, _ = writer.Write(data)
		_ = writer.Close()
		sizes[name] = [2]int{len(data), compressed.Len()}
		contents[name] = string(data)
		t.Logf("bundle %s: %d bytes minified, %d bytes gzip", name, len(data), compressed.Len())
	}
	// String literals survive minification: each marks one runtime feature.
	markers := map[string]string{"realtime": `"RealtimeError"`, "browser_socket": `"connect_failed"`, "shared_connection": `"connect_timeout"`, "forms": `"form_binding"`, "descriptors": `"unknown_operation"`}
	for name, included := range map[string][]string{"members_http": nil, "members_forms": {"forms", "descriptors"}, "live_realtime": {"realtime"}, "live_page": {"realtime", "browser_socket", "shared_connection"}, "full_all": {"realtime", "forms", "descriptors"}} {
		for feature, marker := range markers {
			if present, want := strings.Contains(contents[name], marker), slices.Contains(included, feature); present != want {
				t.Fatalf("bundle %s: %s included=%v, want %v", name, feature, present, want)
			}
		}
	}
	if sizes["members_http"][1] >= sizes["full_http"][1] {
		t.Fatal("a surface bundle is not smaller than the full SDK's", sizes["members_http"], sizes["full_http"])
	}
	// The locale literal stands alone: no embedded manifest or runtime follows it.
	const manifest = `"error_type":`
	if !strings.Contains(contents["members_http"], manifest) || strings.Contains(contents["locales_only"], manifest) || !strings.Contains(contents["locales_only"], `"ms"`) || sizes["locales_only"][0] > 512 {
		t.Fatal("catalogLocales pulled in the manifest or runtime", sizes["locales_only"])
	}
	// The runtime needs only the plural messages. The definitions of the others come with contractMetadata.
	for name, described := range map[string]bool{"members_http": false, "full_all": false, "metadata": true} {
		if !strings.Contains(contents[name], `"key":"cart.items"`) || strings.Contains(contents[name], `"key":"welcome"`) != described {
			t.Fatalf("bundle %s: definition of a message without a plural, want %v", name, described)
		}
	}
}

// Audit 3 claim 15. SignedURLInfo (http/signed_route.go:14): "Permanent links
// carry no expiry parameter". A route that accepts permanent links must not
// advertise `expires` as a required query parameter in OpenAPI.
func TestOpenAPIDoesNotRequireExpiresOnARoutePermittingPermanentSignedLinks(t *testing.T) {
	source, err := fixture(t).Manifest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	document, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var permanent bool
	for _, op := range document.HTTP {
		if op.Name == "membersSigned" && op.Route.SignedURL != nil {
			permanent = op.Route.SignedURL.Permanent
		}
	}
	if !permanent {
		t.Fatal("fixture route no longer accepts permanent signed links")
	}
	rendered, err := openapi.Render(source, openapi.Options{Title: "Consumer", APIVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name     string `json:"name"`
					In       string `json:"in"`
					Required bool   `json:"required"`
				} `json:"parameters"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rendered, &exported); err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	for _, p := range exported.Paths["/members/signed"].Get.Parameters {
		if p.In == "query" {
			required[p.Name] = p.Required
		}
	}
	if !required["signature"] {
		t.Fatalf("signature must stay required: %v", required)
	}
	if required["expires"] {
		t.Fatalf("expires is required although permanent links carry none: %v", required)
	}
}
