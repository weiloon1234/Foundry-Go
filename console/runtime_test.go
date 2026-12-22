package console

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/deployment"
)

func TestExplicitConfigurationSkipsDeploymentDetection(t *testing.T) {
	for _, flag := range []string{"--config", "-config", "--env-file", "-env-file"} {
		for _, args := range [][]string{
			{"down", flag, "explicit", "--help"},
			{"down", flag + "=explicit", "--help"},
			{"down", "--retry", "60", flag, "explicit"},
			{"down", "--retry", "60", flag + "=explicit"},
		} {
			t.Run(strings.Join(args, " "), func(t *testing.T) {
				c := newTestConsole(t, t.TempDir(), testApplication())
				c.detectRuntime = func() (deployment.Runtime, bool, error) {
					t.Fatal("explicit configuration must skip deployment detection")
					return deployment.Runtime{}, false, nil
				}
				_, _, err := execute(t, c, args...)
				if cli.Status(err) != cli.Success && cli.Status(err) != cli.InvalidUsage {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestDeploymentRuntimeDefaultsAndOriginalArguments(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"deploy.toml":   "[services.database]\ndefault = 'deployed'\n",
		"app.env":       "",
		"explicit.toml": "[services.database]\ndefault = 'explicit'\n",
	})
	c := newTestConsole(t, root, testApplication(), greetCommand())
	runtime := deployment.Runtime{ConfigFile: filepath.Join(root, "deploy.toml"), EnvFile: filepath.Join(root, "app.env")}
	c.detectRuntime = func() (deployment.Runtime, bool, error) { return runtime, true, nil }
	original := []string{"fixture:greet", "--name", "Ada"}
	entered := 0
	c.enterRuntime = func(got deployment.Runtime, args []string) error {
		entered++
		if got != runtime || !slices.Equal(args, original) {
			t.Fatalf("Enter got %+v, %v", got, args)
		}
		return nil
	}
	out, _, err := execute(t, c, original...)
	if err != nil || out != "Ada deployed\n" || entered != 1 {
		t.Fatalf("runtime defaults = %q, %v, entered %d", out, err, entered)
	}
	out, _, err = execute(t, c, "fixture:greet", "--name", "Ada", "--config", "explicit.toml")
	if err != nil || out != "Ada explicit\n" || entered != 1 {
		t.Fatalf("explicit configuration = %q, %v", out, err)
	}
	if _, _, err := execute(t, c, "help"); err != nil || entered != 1 {
		t.Fatal("help entered the runtime", err)
	}
}
