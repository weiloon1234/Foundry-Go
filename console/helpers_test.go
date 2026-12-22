package console

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/config/toml"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/seed"
)

// testSettings holds the framework settings behind a field, as applications do.
type testSettings struct {
	App      application.Settings
	PortBase uint16
}

func testDefaults() testSettings {
	return testSettings{App: application.DefaultSettings(), PortBase: 5173}
}

func testLoad(l Load[testSettings]) (testSettings, []config.Entry, error) {
	schema, err := application.SettingsConfigSchema()
	if err != nil {
		return testSettings{}, nil, err
	}
	environment := l.Environment
	if environment == nil {
		environment = os.LookupEnv
	}
	inputs := config.Inputs[application.Settings]{EnvFile: config.EnvFile{Path: l.EnvFile, Name: ".env"}, Environment: environment}
	defaults := testDefaults()
	var report config.Report
	if l.TOMLFile == "" {
		defaults.App, report, err = schema.Load(defaults.App, inputs)
	} else {
		defaults.App, report, err = toml.LoadFile(l.TOMLFile, schema, defaults.App, inputs, toml.Options{})
	}
	if err != nil {
		return testSettings{}, nil, err
	}
	if port, ok := environment("CONSOLE_TEST_PORT_BASE"); ok {
		parsed, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return testSettings{}, nil, err
		}
		defaults.PortBase = uint16(parsed)
	}
	return defaults, report.Entries(), nil
}

func testApplication() Application[testSettings] {
	return Application[testSettings]{
		Name:      "fixture.console",
		Defaults:  testDefaults,
		Load:      testLoad,
		Framework: func(s *testSettings) *application.Settings { return &s.App },
		Compose: func(s testSettings, options ...application.Option) (*application.Builder, error) {
			return application.New(s.App, options...), nil
		},
	}
}

func testSeeders(_ context.Context, _ testSettings, _ *database.DB) (*seed.Registry, error) {
	return seed.New(seed.Definition{ID: "fixture.reference", Run: func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, "SELECT 1")
		return err
	}})
}

func newTestConsole(t *testing.T, root string, app Application[testSettings], commands ...Command[testSettings]) *Console[testSettings] {
	t.Helper()
	c, err := New(root, app, commands...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func execute(t *testing.T, c *Console[testSettings], args ...string) (string, string, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := c.Run(t.Context(), args, cli.Streams{In: strings.NewReader(""), Out: &out, Err: &diagnostics})
	return out.String(), diagnostics.String(), err
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
