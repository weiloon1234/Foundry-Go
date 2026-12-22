package console

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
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
