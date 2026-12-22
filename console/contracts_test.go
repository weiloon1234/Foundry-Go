package console

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

func contractApplication(t *testing.T) Application[testSettings] {
	app := testApplication()
	app.Headless = func(s testSettings) testSettings { s.PortBase = 1; return s }
	app.Contracts = func(ctx context.Context, built *application.App, s testSettings) (Contracts, error) {
		if s.PortBase != 1 {
			t.Error("contracts did not receive headless settings")
		}
		router, err := foundation.Resolve(built.Services(), application.RouterKey)
		if err != nil {
			return Contracts{}, err
		}
		source, err := manifest.Build(ctx, manifest.Sources{HTTP: router})
		return Contracts{Manifest: source, Title: "Console fixture"}, err
	}
	return app
}

func TestContractExportAndCheck(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "generated")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := newTestConsole(t, root, contractApplication(t))
	for _, args := range [][]string{{"contracts:export"}, {"contracts:export", "--dir", "generated"}, {"contracts:check", "--api-version", "1"}} {
		if _, _, err := execute(t, c, args...); cli.Status(err) != cli.InvalidUsage {
			t.Fatalf("%v: %v", args, err)
		}
	}
	args := []string{"contracts:check", "--dir", "generated", "--api-version", "1"}
	if _, _, err := execute(t, c, args...); err == nil {
		t.Fatal("missing artifacts passed freshness")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("check mutated an empty directory", err)
	}
	args[0] = "contracts:export"
	out, diagnostics, err := execute(t, c, args...)
	if err != nil || diagnostics != "" {
		t.Fatal("export failed", err)
	}
	var report typescript.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || len(report.Written) == 0 {
		t.Fatalf("report = %q, %v", out, err)
	}
	openapi, err := os.ReadFile(filepath.Join(dir, "contracts_openapi_foundry.gen.json"))
	if err != nil || !bytes.Contains(openapi, []byte("Console fixture")) {
		t.Fatal("default title missing", err)
	}
	args[0] = "contracts:check"
	if _, _, err := execute(t, c, args...); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "contracts_manifest_foundry.gen.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"contracts:check", "contracts:export"} {
		args[0] = name
		if _, _, err := execute(t, c, args...); err == nil {
			t.Fatalf("%s accepted an edited artifact", name)
		}
	}
}
