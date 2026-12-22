package console

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/devserver"
)

func devApplication() Application[testSettings] {
	app := testApplication()
	app.Development = func(s testSettings) (Development, error) {
		return Development{
			Toolchain:    []DevelopmentTool{{Directory: "web/node_modules", Missing: "dev requires the portal toolchain"}},
			Environment:  []string{"HTTP__ENABLED=true"},
			PortVariable: "CONSOLE_TEST_PORT_BASE",
			PortBase:     s.PortBase,
			Watched:      []string{"config/*.toml"},
			Commands:     []devserver.Command{{Name: "worker", Args: []string{"queue:work", "--connection", "default"}}},
			Helpers:      []devserver.Helper{{Name: "web", Executable: "npm"}},
		}, nil
	}
	return app
}

func TestDevSupervisesTheServerAndItsHelpers(t *testing.T) {
	root := t.TempDir()
	c := newTestConsole(t, root, devApplication())
	if _, _, err := execute(t, c, "dev"); err == nil || !strings.Contains(err.Error(), "portal toolchain") {
		t.Fatal("dev without its toolchain", err)
	}
	writeFiles(t, root, map[string]string{"web/node_modules/keep": "", "dev.toml": ""})
	var options devserver.Options
	c.supervise = func(_ context.Context, o devserver.Options, _ cli.Streams) error {
		options = o
		return nil
	}
	if _, _, err := execute(t, c, "dev", "--port-base", "5190", "--config", "dev.toml"); err != nil {
		t.Fatal(err)
	}
	file := c.inputPath("dev.toml")
	if !slices.Equal(options.Args, []string{"serve", "--config", file}) || !slices.Equal(options.Watched, []string{"config/*.toml", file}) {
		t.Fatalf("server %v watching %v", options.Args, options.Watched)
	}
	if !slices.Equal(options.Env, []string{"HTTP__ENABLED=true", "CONSOLE_TEST_PORT_BASE=5190"}) {
		t.Fatalf("environment %v", options.Env)
	}
	if len(options.Commands) != 1 || options.Commands[0].Name != "worker" || !slices.Equal(options.Commands[0].Args, []string{"queue:work", "--connection", "default", "--config", file}) {
		t.Fatalf("commands %+v", options.Commands)
	}
	if len(options.Helpers) != 1 || options.Helpers[0].Name != "web" {
		t.Fatalf("helpers %+v", options.Helpers)
	}
	if _, _, err := execute(t, c, "dev"); err != nil {
		t.Fatal(err)
	}
	// The configured base stays for server restarts even without the flag.
	if value, ok := devLookup(options.Env)("CONSOLE_TEST_PORT_BASE"); !ok || value != "5173" {
		t.Fatalf("port base = %q (%v)", value, ok)
	}
}

func TestDevPortBaseFlag(t *testing.T) {
	for _, args := range [][]string{{"--port-base", "80"}, {"--port-base", "70000"}, {"--port-base", "-1"}} {
		if _, err := devFlags()(args, io.Discard); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	app := devApplication()
	app.Development = func(testSettings) (Development, error) { return Development{}, nil }
	c := newTestConsole(t, filepath.Clean(t.TempDir()), app)
	if _, _, err := execute(t, c, "dev", "--port-base", "5180"); err == nil || !strings.Contains(err.Error(), "Development.PortVariable") {
		t.Fatal("--port-base without a variable", err)
	}
}

func TestDevCheckReceivesTheProjectDirectory(t *testing.T) {
	var checked string
	app := devApplication()
	declared := app.Development
	app.Development = func(s testSettings) (Development, error) {
		development, err := declared(s)
		development.Check = func(root string) error {
			checked = root
			return nil
		}
		return development, err
	}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"web/node_modules/keep": ""})
	c := newTestConsole(t, root, app)
	c.supervise = func(_ context.Context, options devserver.Options, _ cli.Streams) error { return options.OnChange() }
	if _, _, err := execute(t, c, "dev"); err != nil || checked != c.root || checked == "" {
		t.Fatal(checked, err)
	}
}
