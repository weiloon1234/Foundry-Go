//go:build !race

package consumer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/testkit"
)

// Exercise the consumer's module-selected CLI, including when this fixture is
// downloaded from a private candidate proxy without workspace replacements.
func TestModulePinnedFoundryTool(t *testing.T) {
	testkit.TrackExternalInputs(t)
	t.Parallel()
	goBinary := "go"
	run := func(t *testing.T, args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, goBinary, append([]string{"tool", "foundry"}, args...)...)
		configureCompilerCommand(command)
		command.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
		stdout := &compilerOutput{limit: 64 << 10, cancel: cancel}
		stderr := &compilerOutput{limit: 64 << 10, cancel: cancel}
		command.Stdout, command.Stderr = stdout, stderr
		err := command.Run()
		if err != nil || stdout.exceeded || stderr.exceeded || ctx.Err() != nil {
			t.Fatalf("module-pinned CLI failed: %v\n%s\n%s", err, stdout.String(), stderr.String())
		}
		return stdout.Bytes()
	}
	// The first command also compiles the tool. The others only read, so they run at the same time.
	t.Run("doctor", func(t *testing.T) {
		var report struct {
			Checks []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
				Passed   bool   `json:"passed"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(run(t, "doctor", "--go", goBinary, "--format", "json"), &report); err != nil {
			t.Fatal(err)
		}
		checks := make(map[string]bool)
		for _, check := range report.Checks {
			if check.Required && !check.Passed {
				t.Fatal("required prerequisite failed", check.Name)
			}
			checks[check.Name] = check.Passed
		}
		for _, name := range []string{"go", "module", "framework", "go-requirement"} {
			if !checks[name] {
				t.Fatal("missing successful prerequisite", name)
			}
		}
	})
	t.Run("generate check", func(t *testing.T) {
		t.Parallel()
		run(t, "generate", "--recursive", "--check", "--dir", "productionprofile")
	})
	t.Run("deploy help", func(t *testing.T) {
		t.Parallel()
		if output := run(t, "deploy", "help"); !bytes.Contains(output, []byte("make deploy")) {
			t.Fatalf("deploy help omitted make deploy: %s", output)
		}
	})
}
