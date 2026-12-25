package console

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

func TestJobsParsingAndHelpAreServiceFree(t *testing.T) {
	loads := 0
	c := newTestConsole(t, t.TempDir(), counted(testApplication(), &loads))
	for _, args := range [][]string{
		{"jobs", "--help"}, {"help", "jobs"},
		{"jobs", "failed", "--help"}, {"jobs", "inspect", "--help"}, {"jobs", "retry", "--help"},
		{"jobs", "--config", "missing.toml", "--env-file", "missing.env", "failed", "--help"},
	} {
		out, diagnostics, err := execute(t, c, args...)
		if cli.Status(err) != cli.Success || out == "" || diagnostics != "" {
			t.Fatal("job help lost its output", args, err)
		}
	}
	for _, args := range [][]string{
		{"jobs"}, {"jobs", "unknown"}, {"jobs", "retry"}, {"jobs", "inspect", "--id", "invalid"},
		{"jobs", "failed", "--limit", "101"}, {"jobs", "failed", "--connection", "bad name"},
		{"jobs", "--config"}, {"jobs", "failed", "--unknown"},
	} {
		out, _, err := execute(t, c, args...)
		if cli.Status(err) != cli.InvalidUsage || out != "" {
			t.Fatal("invalid job operation reached configuration", args, err)
		}
	}
	if loads != 0 {
		t.Fatal("job parsing loaded configuration")
	}
}

func TestJobsConfigurationRemainsExplicit(t *testing.T) {
	c := newTestConsole(t, t.TempDir(), testApplication())
	for _, option := range []string{"--config", "--env-file"} {
		out, _, err := execute(t, c, "jobs", option, filepath.Join(t.TempDir(), "missing"), "failed", "--format", "json")
		if err == nil || out != "" {
			t.Fatal("missing explicit job configuration was ignored", err)
		}
	}
}

func TestJobsRunWithoutTheWebServer(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"profile.toml": `
[http.server]
max_connections = -1

[realtime]
enabled = true
shared = true

[services.jobs.connections.default]
driver = "memory"
`})
	c := newTestConsole(t, root, testApplication())
	out, _, err := execute(t, c, "jobs", "--config", "profile.toml", "stats", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var stats jobs.QueueStats
	if err := json.Unmarshal([]byte(out), &stats); err != nil || stats != (jobs.QueueStats{}) {
		t.Fatalf("jobs stats = %q: %v", strings.TrimSpace(out), err)
	}
}

func TestCommandLogsUseTheApplicationTimeZoneAndHideCredentials(t *testing.T) {
	root := t.TempDir()
	for zone, offset := range map[string]string{"": "Z", "time_zone = \"Asia/Kuala_Lumpur\"": "+08:00"} {
		writeFiles(t, root, map[string]string{"profile.toml": zone + `

[services.jobs.connections.default]
driver = "memory"
`})
		app := testApplication()
		app.Compose = func(s testSettings, options ...application.Option) (*application.Builder, error) {
			return application.New(s.App, options...).Register(foundation.Module{Name: "fixture.logs", OnBoot: func(_ context.Context, r *foundation.Runtime) error {
				r.Logger().Warn("fixture booted", "password", "hunter2")
				return nil
			}}), nil
		}
		_, diagnostics, err := execute(t, newTestConsole(t, root, app), "jobs", "--config", "profile.toml", "stats")
		if err != nil {
			t.Fatal(err)
		}
		var record struct{ Time, Msg string }
		for line := range strings.Lines(diagnostics) {
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatal(err, diagnostics)
			}
			if record.Msg == "fixture booted" {
				break
			}
		}
		if record.Msg != "fixture booted" || !strings.HasSuffix(record.Time, offset) {
			t.Errorf("%q: record %+v, want a time that ends in %s", zone, record, offset)
		}
		if strings.Contains(diagnostics, "hunter2") {
			t.Errorf("%q: a command logged a credential: %s", zone, diagnostics)
		}
	}
}

func TestConfigurationFlagsApplyBehindTheMaintenanceFlag(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"profile.toml": `
[services.jobs.connections.default]
driver = "memory"
`})
	c := newTestConsole(t, root, testApplication())
	out, _, err := execute(t, c, cli.DuringMaintenance, "jobs", "--config", "profile.toml", "stats", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var stats jobs.QueueStats
	if err := json.Unmarshal([]byte(out), &stats); err != nil {
		t.Fatalf("jobs stats = %q: %v", strings.TrimSpace(out), err)
	}
	for _, name := range []string{"down", "up", "maintenance:status"} {
		out, _, err := execute(t, c, cli.DuringMaintenance, name, "--config", "profile.toml", "--help")
		if cli.Status(err) != cli.Success || out == "" {
			t.Fatal("maintenance command lost its configuration flags", name, err)
		}
	}
	if _, _, err := execute(t, c, cli.DuringMaintenance); cli.Status(err) != cli.InvalidUsage {
		t.Fatal("a bare maintenance flag is not a usage error", err)
	}
}
