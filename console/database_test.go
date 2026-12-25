package console

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
)

type probeArgs struct{ Reason string }

var errProfileInspected = errors.New("profile inspected")

func probeCommand(options DatabaseOptions[testSettings]) Command[testSettings] {
	return Database("fixture:probe", "Probe the selected database", Arguments[probeArgs]{
		Flags: func(f *flag.FlagSet, a *probeArgs) { f.StringVar(&a.Reason, "reason", "", "reason") },
	}, func(Selected[testSettings]) (cli.Handler[probeArgs], error) {
		return func(context.Context, probeArgs, cli.Streams) error { return nil }, nil
	}, options)
}

func withConnections(app Application[testSettings], change func(*testSettings)) Application[testSettings] {
	load := app.Load
	app.Load = func(l Load[testSettings]) (testSettings, []config.Entry, error) {
		settings, entries, err := load(l)
		connection := infrastructure.DefaultConnectionSettings()
		connection.ReadEnabled = true
		settings.App.Services.Database.Default = "primary"
		settings.App.Services.Database.Connections = infrastructure.DatabaseConnections{"primary": connection, "reporting": connection}
		if change != nil {
			change(&settings)
		}
		return settings, entries, err
	}
	return app
}

func TestDatabaseCommandParsingIsServiceFree(t *testing.T) {
	loads := 0
	app := testApplication()
	app.Seeders = testSeeders
	c := newTestConsole(t, t.TempDir(), counted(app, &loads), probeCommand(DatabaseOptions[testSettings]{}))
	for _, args := range [][]string{{"migrate", "--help"}, {"migrate:status", "--help"}, {"migrate:show", "--help"}, {"db:seed", "--help"}, {"fixture:probe", "--help"}} {
		out, diagnostics, err := execute(t, c, args...)
		if cli.Status(err) != cli.Success || out == "" || diagnostics != "" {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"migrate"}, {"migrate", "--database", "bad name"}, {"db:seed", "--database", "primary", "--id", "bad name"}, {"db:seed", "--database", "primary", "--id", "a.b", "--id", "a.b"}, {"migrate:show"}, {"migrate:show", "--migration", "not-a-key"}, {"migrate:fresh"}, {"fixture:probe"}, {"fixture:probe", "--database", "bad name"}} {
		out, _, err := execute(t, c, args...)
		if cli.Status(err) != cli.InvalidUsage || out != "" {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if loads != 0 {
		t.Fatal("invalid database arguments reached configuration")
	}
	out, _, err := execute(t, c, "db:seed:list")
	if err != nil || !json.Valid([]byte(out)) || !strings.Contains(out, "fixture.reference") || loads != 0 {
		t.Fatalf("db:seed:list = %q, %v", out, err)
	}
}

func TestSelectedDatabaseRefusals(t *testing.T) {
	tokens := func(settings *testSettings) {
		settings.App.Features.Auth.Tokens.Enabled = true
		settings.App.Features.Auth.Tokens.Database = "reporting"
	}
	for _, test := range []struct {
		name   string
		change func(*testSettings)
		args   []string
		want   string
	}{
		{"unknown", nil, []string{"fixture:probe", "--database", "unknown"}, `--database selects "unknown", which is not in services.database.connections`},
		{"unknown migration", nil, []string{"migrate", "--database", "unknown"}, `selects "unknown", which is not in services.database.connections`},
		{"tokens disabled", nil, []string{"fixture:probe", "--database", "primary"}, "identity token database"},
		{"other identity", tokens, []string{"fixture:probe", "--database", "primary"}, "identity token database"},
		{"seed identity", tokens, []string{"db:seed", "--database", "primary"}, "identity token database"},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := testApplication()
			app.Seeders = testSeeders
			c := newTestConsole(t, t.TempDir(), withConnections(app, test.change), probeCommand(DatabaseOptions[testSettings]{Identity: true}))
			out, _, err := execute(t, c, test.args...)
			if err == nil || !strings.Contains(err.Error(), test.want) || out != "" {
				t.Fatalf("%v = %v, want %q", test.args, err, test.want)
			}
		})
	}
}

// Both reach the profile hook of the application, after the identity check.
func TestIdentityDatabaseFollowsTheApplication(t *testing.T) {
	enable := func(name database.ConnectionName) func(*testSettings) {
		return func(s *testSettings) {
			s.App.Features.Auth.Tokens.Enabled, s.App.Features.Auth.Tokens.Database = true, name
		}
	}
	for _, test := range []struct {
		name    string
		change  func(*testSettings)
		command string
	}{
		{"unset token database", enable(""), "fixture:probe"},
		{"seed the unset token database", enable(""), "db:seed"},
		{"seed without tokens", nil, "db:seed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := withConnections(testApplication(), test.change)
			app.Seeders = testSeeders
			app.Compose = func(testSettings, ...application.Option) (*application.Builder, error) {
				return nil, errProfileInspected
			}
			c := newTestConsole(t, t.TempDir(), app, probeCommand(DatabaseOptions[testSettings]{Identity: true}))
			if _, _, err := execute(t, c, test.command, "--database", "primary"); !errors.Is(err, errProfileInspected) {
				t.Fatal(err)
			}
		})
	}
}

func TestSelectedDatabaseProfileKeepsOnlyThePrimaryPool(t *testing.T) {
	app := testApplication()
	app.Headless = func(s testSettings) testSettings { s.PortBase = 1; return s }
	command := probeCommand(DatabaseOptions[testSettings]{Profile: func(settings testSettings, profile *testSettings) ([]foundation.ProviderID, error) {
		database := profile.App.Services.Database
		connection := database.Connections["reporting"]
		names := len(database.Connections)
		if profile.App.HTTP.Enabled || database.Default != "reporting" || names != 1 || connection.ReadEnabled {
			t.Errorf("database-only profile: http %v, default %q, %d connections, replicas %v", profile.App.HTTP.Enabled, database.Default, names, connection.ReadEnabled)
		}
		if settings.PortBase != 1 || len(settings.App.Services.Database.Connections) != 2 || !settings.App.Services.Database.Connections["reporting"].ReadEnabled {
			t.Error("profile hook did not receive the loaded headless settings")
		}
		if !slices.Equal(profile.App.Features.Locales.Locales, settings.App.Features.Locales.Locales) || profile.App.TimeZone != "Asia/Kuala_Lumpur" {
			t.Error("database runtime replaced configured locales or time zone")
		}
		if database.SlowQueryThreshold != time.Second || database.MaxConnections != 7 {
			t.Errorf("database runtime has the slow query threshold %v and %d connections at most", database.SlowQueryThreshold, database.MaxConnections)
		}
		if profile.App.Encryption.KeyID != "current" || len(profile.App.Encryption.Previous) != 1 {
			t.Error("database runtime cannot read the application's encrypted fields")
		}
		return nil, errProfileInspected
	}})
	c := newTestConsole(t, t.TempDir(), withConnections(app, func(s *testSettings) {
		s.App.TimeZone = "Asia/Kuala_Lumpur"
		s.App.Services.Database.SlowQueryThreshold, s.App.Services.Database.MaxConnections = time.Second, 7
		s.App.Encryption = application.EncryptionSettings{KeyID: "current", Previous: application.EncryptionKeys{"retired": {}}}
	}), command)
	if _, _, err := execute(t, c, "fixture:probe", "--database", "reporting"); !errors.Is(err, errProfileInspected) {
		t.Fatal(err)
	}
}
