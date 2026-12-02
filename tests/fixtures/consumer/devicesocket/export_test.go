package devicesocket_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"foundry.test/consumer/devicesocket"
	"foundry.test/consumer/devicesocket/wire"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func TestPlainRouteClientExports(t *testing.T) {
	dir := t.TempDir()
	if err := devicesocket.Export(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	checkManifest := func(data []byte) {
		t.Helper()
		var doc manifest.Document
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Version != 14 || len(doc.RawRoutes) != 1 || len(doc.HTTP) != 2 || doc.HTTP[0].Route.ID != "workers.challenge" || doc.HTTP[1].Route.ID != "workers.status" {
			t.Fatal("unexpected worker route inventory")
		}
		r := doc.RawRoutes[0]
		if !r.Raw || r.ID != "workers.connect" || r.Method != h.GET || r.Access != h.Public || r.Path != "/workers/connect" || !slices.Equal(r.Middlewares, []h.MiddlewareID{h.SecurityHeadersMiddlewareID}) {
			t.Fatal("missing raw route metadata")
		}
	}
	checkManifest(read("worker_manifest_foundry.gen.json"))
	for _, name := range []string{"worker_foundry.gen.ts", "worker_workers_foundry.gen.ts"} {
		ts := string(read(name))
		_, rest, ok := strings.Cut(ts, "export const manifestJSON = ")
		literal, _, end := strings.Cut(rest, ";\n")
		if !ok || !end {
			t.Fatal("missing embedded manifest", name)
		}
		decoded, err := strconv.Unquote(literal)
		if err != nil {
			t.Fatal(err)
		}
		checkManifest([]byte(decoded))
		if strings.Contains(ts, "workersConnect") || strings.Contains(ts, "WorkerFrame") || strings.Contains(ts, "CoordinatorFrame") || !strings.Contains(ts, "workersChallenge") || !strings.Contains(ts, "workersStatus") {
			t.Fatal("incorrect typed client surface", name)
		}
	}
	api := read("worker_openapi_foundry.gen.json")
	var doc struct{ Paths map[string]json.RawMessage }
	if err := json.Unmarshal(api, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Paths) != 2 || doc.Paths["/workers/challenge"] == nil || doc.Paths["/workers/status"] == nil || bytes.Contains(api, []byte("WorkerFrame")) {
		t.Fatal("unexpected worker OpenAPI surface")
	}
}

type ConflictDetails struct {
	Ticket string `json:"ticket"`
}

func TestConnectErrorProjection(t *testing.T) {
	const root = "foundry.test/consumer/devicesocket_test.ConflictDetails"
	desc := contract.DefineJSON[ConflictDetails](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "ticket", Type: "string", Required: true}}},
		{ID: "string", Kind: contract.StringKind},
	}})
	decl := h.DefineErrorDetails("challenge_in_use", 409, "Challenge in use.", desc)
	d := wire.WorkerFrameJSON()
	out := wire.CoordinatorFrameJSON()
	final, _ := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
	route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Access: h.Public, Method: h.GET}, h.StaticPath("/workers/connect"))
	reg := h.HandlePlainWebSocket(route, guestAdmission(), plain.DefaultLimits(), d, out, final, func(context.Context, h.NoQuery, devicesocket.Socket) error { return nil }, h.Errors(decl))
	typed := func(id h.RouteID, path string, opts ...h.EndpointOption) h.RouteRegistration {
		r := h.DefineRoute(h.RouteSpec{ID: id, Access: h.Public, Method: h.GET}, h.StaticPath(path))
		return h.DefineEndpoint(r, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204), opts...).Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
			return h.NoContent{}, nil
		})
	}
	router, err := h.NewRouter(reg, typed("workers.status", "/workers/status"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Project(manifest.Selection{Routes: []h.RouteID{"workers.connect"}}); !errors.Is(err, fault.Missing) {
		t.Fatal("raw-only selection", err)
	}
	dir := t.TempDir()
	_, err = typescript.Generate(t.Context(), m, typescript.Options{Dir: dir, Prefix: "worker", OpenAPI: openapi.Options{Title: "Workers", APIVersion: "1"}, Surfaces: []typescript.Surface{
		{Name: "status", Routes: []h.RouteID{"workers.connect", "workers.status"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"worker_manifest_foundry.gen.json", "worker_openapi_foundry.gen.json", "worker_foundry.gen.ts", "worker_status_foundry.gen.ts"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		wantDetails := name != "worker_status_foundry.gen.ts"
		if name == "worker_openapi_foundry.gen.json" {
			var doc struct {
				Paths      map[string]json.RawMessage
				Components struct {
					Schemas map[string]struct {
						ID string `json:"x-foundry-type-id"`
					}
				}
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, node := range doc.Components.Schemas {
				if node.ID == root {
					found = true
				}
			}
			if !found || doc.Paths["/workers/connect"] != nil {
				t.Fatal("incorrect OpenAPI components or paths")
			}
			continue
		}
		if strings.HasSuffix(name, ".ts") && bytes.Contains(data, []byte("export type ConflictDetails =")) != wantDetails {
			t.Fatal("incorrect generated details type", name)
		}
		for _, word := range []string{"challenge_in_use", "ConflictDetails"} {
			if bytes.Contains(data, []byte(word)) != wantDetails {
				t.Fatalf("%s presence in %s", word, name)
			}
		}
		for _, word := range []string{"workersConnect", "WorkerFrame", "CoordinatorFrame", "WorkerHeaders", "WorkerIdentity"} {
			if bytes.Contains(data, []byte(word)) {
				t.Fatalf("%s escaped into %s", word, name)
			}
		}
		if name == "worker_status_foundry.gen.ts" && (!bytes.Contains(data, []byte("workers.connect")) || !bytes.Contains(data, []byte("workersStatus"))) {
			t.Fatal("lost selected route inventory")
		}
	}
	shared, err := h.NewRouter(reg, typed("workers.audit", "/workers/audit", h.Errors(decl)))
	if err != nil {
		t.Fatal(err)
	}
	full, err := manifest.Build(t.Context(), manifest.Sources{HTTP: shared})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := full.Project(manifest.Selection{Routes: []h.RouteID{"workers.audit"}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := selected.JSON()
	if err != nil || !bytes.Contains(data, []byte(root)) || !bytes.Contains(data, []byte("challenge_in_use")) {
		t.Fatal("typed reference lost its declared details", err)
	}

}
