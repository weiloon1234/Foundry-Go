package console

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

type greetArgs struct{ Name string }

func greetArguments() Arguments[greetArgs] {
	return Arguments[greetArgs]{
		Flags: func(f *flag.FlagSet, a *greetArgs) { f.StringVar(&a.Name, "name", "", "name to greet") },
		Validate: func(a greetArgs) error {
			if a.Name == "" {
				return cli.Usage("--name is required")
			}
			return nil
		},
	}
}

func greetCommand() Command[testSettings] {
	return Configured("fixture:greet", "Greet with the loaded settings", greetArguments(), func(_ context.Context, s testSettings, a greetArgs, streams cli.Streams) error {
		_, err := io.WriteString(streams.Out, a.Name+" "+string(s.App.Services.Database.Default)+"\n")
		return err
	})
}

func counted(app Application[testSettings], loads *int) Application[testSettings] {
	load := app.Load
	app.Load = func(l Load[testSettings]) (testSettings, []config.Entry, error) {
		*loads++
		return load(l)
	}
	return app
}

func TestHelpParsingAndInspectionDoNotLoadConfiguration(t *testing.T) {
	loads := 0
	app := testApplication()
	app.Seeders = testSeeders
	c := newTestConsole(t, t.TempDir(), counted(app, &loads), greetCommand())
	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}, {"help", "help"}, {"help", "serve"}, {"serve", "--help"}, {"config:check", "--help"}, {"fixture:greet", "--help"}, {"make:request", "--help"}, {"route:list", "--help"}, {"db:seed", "--help"}, {"db:seed:list"}, {"command:list"}, {"about"}} {
		out, diagnostics, err := execute(t, c, args...)
		if cli.Status(err) != cli.Success || out == "" || diagnostics != "" {
			t.Fatalf("%v did not work without configuration: %v", args, err)
		}
	}
	for _, args := range [][]string{{"unknown"}, {"serve", "--unknown"}, {"about", "extra"}, {"fixture:greet"}, {"fixture:greet", "extra"}, {"make:model", "lowercase", "--dir", "."}, {"test", "--count", "0"}, {"test", "-timeout", "0s"}, {"queue:work"}} {
		out, _, err := execute(t, c, args...)
		if cli.Status(err) != cli.InvalidUsage || out != "" {
			t.Fatalf("%v: status %d, stdout %q, %v", args, cli.Status(err), out, err)
		}
	}
	if loads != 0 {
		t.Fatalf("configuration loaded %d times", loads)
	}
	out, _, err := execute(t, c, "fixture:greet", "--name", "Ada")
	if err != nil || !strings.HasPrefix(out, "Ada ") || loads != 1 {
		t.Fatalf("configured command = %q after %d loads: %v", out, loads, err)
	}
}

func TestCatalogDescriptionsAndOptionalCommands(t *testing.T) {
	c := newTestConsole(t, t.TempDir(), testApplication(), greetCommand())
	out, _, err := execute(t, c, "command:list")
	if err != nil {
		t.Fatal(err)
	}
	var commands []commandInfo
	if err := json.Unmarshal([]byte(out), &commands); err != nil {
		t.Fatal(err)
	}
	listed := make(map[cli.Name]commandInfo)
	for _, command := range commands {
		listed[command.Name] = command
		if _, _, err := execute(t, c, string(command.Name), "--help"); cli.Status(err) != cli.Success {
			t.Fatalf("advertised command %s has no help: %v", command.Name, err)
		}
	}
	for name, want := range map[cli.Name]requirement{"about": noServices, "serve": httpRuntime, "queue:work": workerRuntime, "schedule:work": schedulerRuntime, "jobs": jobsRuntime, "down": maintenanceRuntime, "migrate": settingsOnly, "generate": developmentTools, "fixture:greet": settingsOnly} {
		if listed[name].Requires != want || listed[name].CheckStart != want.service() {
			t.Errorf("%s requires %q and accepts a start check: %t, want %q", name, listed[name].Requires, listed[name].CheckStart, want)
		}
	}
	if listed["fixture:greet"].Arguments != "console.greetArgs" {
		t.Errorf("arguments type = %q", listed["fixture:greet"].Arguments)
	}
	for _, absent := range []cli.Name{"contracts:export", "contracts:check", "db:seed", "db:seed:list", "dev", "setup"} {
		if _, ok := listed[absent]; ok {
			t.Errorf("%s registered without its hook", absent)
		}
		if _, _, err := execute(t, c, string(absent)); cli.Status(err) != cli.InvalidUsage {
			t.Errorf("%s = %v, want unknown command", absent, err)
		}
	}
}

func TestRegistrationRefusals(t *testing.T) {
	noop := func(context.Context, noArgs, cli.Streams) error { return nil }
	standalone := func(name cli.Name) Command[testSettings] {
		return Standalone[testSettings](name, "test command", emptyFlags(), noop)
	}
	reserved := Configured("fixture:reserved", "test command", Arguments[greetArgs]{Flags: func(f *flag.FlagSet, a *greetArgs) { f.StringVar(&a.Name, "config", "", "") }}, func(context.Context, testSettings, greetArgs, cli.Streams) error { return nil })
	for _, test := range []struct {
		name     string
		commands []Command[testSettings]
		want     string
	}{
		{"twice", []Command[testSettings]{standalone("fixture:one"), standalone("fixture:one")}, "duplicate console command fixture:one"},
		{"built-in", []Command[testSettings]{standalone("serve")}, "duplicate console command serve"},
		{"scaffold", []Command[testSettings]{standalone("make:model")}, "duplicate console command make:model"},
		{"zero", []Command[testSettings]{{}}, "was not declared"},
		{"bad name", []Command[testSettings]{standalone("Bad Name")}, "Bad Name"},
		{"reserved flag", []Command[testSettings]{reserved}, "fixture:reserved"},
		{"no handler", []Command[testSettings]{Standalone[testSettings, noArgs]("fixture:none", "test command", emptyFlags(), nil)}, "fixture:none"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := New(t.TempDir(), testApplication(), test.commands...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("New = %v, want %q", err, test.want)
			}
		})
	}
	for field, remove := range map[string]func(*Application[testSettings]){
		"Name":      func(a *Application[testSettings]) { a.Name = "" },
		"Defaults":  func(a *Application[testSettings]) { a.Defaults = nil },
		"Load":      func(a *Application[testSettings]) { a.Load = nil },
		"Framework": func(a *Application[testSettings]) { a.Framework = nil },
		"Compose":   func(a *Application[testSettings]) { a.Compose = nil },
		"Setup":     func(a *Application[testSettings]) { a.Setup.Directories = []string{"../outside"} },
	} {
		app := testApplication()
		remove(&app)
		if _, err := New(t.TempDir(), app); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "Application."+field) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestConfigurationFlagsBeforeAndAfterTheCommand(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"app.toml": "[services.database]\ndefault = \"chosen\"\n"})
	c := newTestConsole(t, root, testApplication(), greetCommand())
	for _, args := range [][]string{
		{"fixture:greet", "--config", "app.toml", "--name", "Ada"},
		{"fixture:greet", "--name", "Ada", "--config=app.toml"},
	} {
		out, _, err := execute(t, c, args...)
		if err != nil || out != "Ada chosen\n" {
			t.Fatalf("%v = %q, %v", args, out, err)
		}
	}
	// Configuration flags belong to the command, not before it.
	if _, _, err := execute(t, c, "--config", "app.toml", "fixture:greet", "--name", "Ada"); cli.Status(err) != cli.InvalidUsage {
		t.Fatal("leading configuration flag accepted", err)
	}
}

func TestConfigurationCommandsAreMachineReadableAndPrivate(t *testing.T) {
	t.Setenv("SERVICES__NAMESPACE__APPLICATION", "private-canary")
	c := newTestConsole(t, t.TempDir(), testApplication())
	for _, name := range []string{"config:check", "config:inspect"} {
		out, diagnostics, err := execute(t, c, name)
		if err != nil || diagnostics != "" || !json.Valid([]byte(out)) {
			t.Fatal("invalid command output", name, err)
		}
		if strings.Contains(out, "private-canary") {
			t.Fatal("configuration command exposed a value")
		}
	}
	if _, _, err := execute(t, c, "config:check", "--env-file", "missing"); err == nil {
		t.Fatal("explicit missing configuration was ignored")
	}
}

func TestInspectionDoesNotOpenConnections(t *testing.T) {
	t.Setenv("SERVICES__REDIS__DEFAULT", "unused")
	t.Setenv("SERVICES__REDIS__CONNECTIONS", `{"unused":{"host":"unreachable.invalid","password":"private-inventory-canary"}}`)
	c := newTestConsole(t, t.TempDir(), testApplication())
	out, diagnostics, err := execute(t, c, "redis:keys")
	if err != nil || diagnostics != "" || strings.TrimSpace(out) != "[]" {
		t.Fatalf("redis:keys = %v, %q, %q", err, out, diagnostics)
	}
	out, diagnostics, err = execute(t, c, "route:list")
	if err != nil || diagnostics != "" || !json.Valid([]byte(out)) {
		t.Fatalf("route:list = %v, %q, %q", err, out, diagnostics)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output unavailable") }

func TestFailedOutputAndCanceledCommandsFail(t *testing.T) {
	c := newTestConsole(t, t.TempDir(), testApplication())
	for _, args := range [][]string{{"help"}, {"serve", "--help"}, {"command:list"}, {"about"}} {
		err := c.Run(t.Context(), args, cli.Streams{In: strings.NewReader(""), Out: failingWriter{}, Err: io.Discard})
		if cli.Status(err) != cli.Failure {
			t.Fatalf("%v suppressed output failure: %v", args, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Run(ctx, []string{"about"}, cli.Streams{In: strings.NewReader(""), Out: io.Discard, Err: io.Discard}); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled command ran", err)
	}
}

func TestDisabledRuntimesAreRefused(t *testing.T) {
	t.Setenv("HTTP__ENABLED", "false")
	c := newTestConsole(t, t.TempDir(), testApplication())
	for args, want := range map[string]string{
		"serve":                          "serve requires",
		"route:list":                     "route:list requires",
		"schedule:list":                  "schedule command requires",
		"schedule:work":                  "schedule command requires",
		"queue:work --connection absent": "queue:work requires",
	} {
		_, _, err := execute(t, c, strings.Fields(args)...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %v, want %q", args, err, want)
		}
	}
}

func TestCheckStartCoversTheRuntimeCommands(t *testing.T) {
	root, logs := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{"profile.toml": `
[log.channels.default.sink]
driver = "file"
path = "` + filepath.Join(logs, "app.jsonl") + `"
[scheduler]
enabled = true
[worker]
enabled = true
connection = "default"
[services.jobs.connections.default]
driver = "memory"
[services.coordination]
enabled = true
driver = "memory"
`})
	complete := testApplication()
	complete.Compose = func(s testSettings, options ...application.Option) (*application.Builder, error) {
		return application.New(s.App, options...).Schedules(func(application.Services) ([]schedule.Declaration, error) {
			hourly, err := schedule.Every("fixture", time.Hour, func(context.Context, schedule.Invocation) error { return nil })
			return []schedule.Declaration{hourly}, err
		}), nil
	}
	broken := complete
	broken.Compose = func(s testSettings, options ...application.Option) (*application.Builder, error) {
		if s.App.HTTP.Enabled {
			return complete.Compose(s, options...)
		}
		return nil, errors.New("password=hunter2")
	}
	commands := []string{"serve", "queue:work --connection default", "schedule:work"}
	for _, test := range []struct {
		name  string
		app   Application[testSettings]
		fails []string
	}{{"complete", complete, nil}, {"broken background", broken, commands[1:]}} {
		t.Run(test.name, func(t *testing.T) {
			c := newTestConsole(t, root, test.app)
			for _, name := range commands {
				args := append([]string{cli.CheckStart}, strings.Fields(name)...)
				out, _, err := execute(t, c, append(args, "--config", "profile.toml")...)
				var answer struct {
					CanStart   bool              `json:"can_start"`
					Diagnostic *fault.Diagnostic `json:"diagnostic"`
				}
				if err := json.Unmarshal([]byte(out), &answer); err != nil || strings.Contains(out, "hunter2") {
					t.Fatalf("%s answered %q: %v", name, out, err)
				}
				fails := slices.Contains(test.fails, name)
				if answer.CanStart == fails || (err != nil) != fails || (answer.Diagnostic != nil) != fails {
					t.Errorf("%s answered %q: %v", name, out, err)
				}
			}
		})
	}
	// The running release owns its log file, and a second owner would be refused.
	if opened, err := os.ReadDir(logs); err != nil || len(opened) != 0 {
		t.Errorf("a start check opened log files: %v %v", opened, err)
	}
	c := newTestConsole(t, root, testApplication())
	for _, name := range []string{"config:check", "migrate", "down", "jobs"} {
		if out, _, err := execute(t, c, cli.CheckStart, name); cli.Status(err) != cli.InvalidUsage || out != "" {
			t.Errorf("%s accepted a start check: %q %v", name, out, err)
		}
	}
}

func TestBackgroundOverridesAndKernelHook(t *testing.T) {
	app := testApplication()
	var publishers []bool
	var overrides []config.Override[testSettings]
	app.Background = func(publisher bool) []config.Override[testSettings] {
		publishers = append(publishers, publisher)
		return []config.Override[testSettings]{{}}
	}
	load := app.Load
	app.Load = func(l Load[testSettings]) (testSettings, []config.Entry, error) {
		overrides = l.Overrides
		return load(l)
	}
	c := newTestConsole(t, t.TempDir(), app)
	_, _, _ = execute(t, c, "schedule:list")
	if len(overrides) != 1 || !slices.Equal(publishers, []bool{false}) {
		t.Fatalf("schedule:list used %d overrides, publisher %v", len(overrides), publishers)
	}
	_, _, _ = execute(t, c, "schedule:work")
	_, _, _ = execute(t, c, "queue:work", "--connection", "default")
	if !slices.Equal(publishers, []bool{false, true, true}) {
		t.Fatalf("publisher = %v", publishers)
	}
}
