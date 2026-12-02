package devicesocket_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"foundry.test/consumer/devicesocket"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	h "github.com/weiloon1234/Foundry-Go/http"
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
		if doc.Version != 14 || len(doc.RawRoutes) != 1 || len(doc.HTTP) != 1 || doc.HTTP[0].Route.ID != "workers.status" {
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
		if strings.Contains(ts, "workersConnect") || strings.Contains(ts, "WorkerFrame") || strings.Contains(ts, "CoordinatorFrame") || !strings.Contains(ts, "workersStatus") {
			t.Fatal("incorrect typed client surface", name)
		}
	}
	api := read("worker_openapi_foundry.gen.json")
	var doc struct{ Paths map[string]json.RawMessage }
	if err := json.Unmarshal(api, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Paths) != 1 || doc.Paths["/workers/status"] == nil || bytes.Contains(api, []byte("WorkerFrame")) {
		t.Fatal("unexpected worker OpenAPI surface")
	}
}
