package doctor

import (
	"context"
	"errors"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNativeDoctorReadsSelectedModuleWithoutBuildingIt(t *testing.T) {
	testkit.TrackExternalInputs(t)
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(t.Context(), Options{Dir: root, Go: tool, Gopls: os.Getenv("FOUNDRY_TEST_GOPLS"), RequireGopls: os.Getenv("FOUNDRY_TEST_GOPLS") != "", Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Checks) < 4 {
		t.Fatal("native doctor omitted module checks")
	}
}

// The offline environment turns the go env file off, so a module cache saved
// there with `go env -w` is passed on as a variable.
func TestOfflineProbesKeepTheSavedModuleCache(t *testing.T) {
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cache, workspace, file := filepath.Join(dir, "modcache"), filepath.Join(dir, "gopath"), filepath.Join(dir, "env")
	if err := os.WriteFile(file, []byte("GOMODCACHE="+cache+"\nGOPATH="+workspace+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A variable the process sets keeps precedence over the saved value.
	own := "GOPATH=" + filepath.Join(dir, "own")
	environment := offlineEnvironment([]string{"GOENV=" + file, own})
	if !slices.Contains(environment, "GOMODCACHE="+cache) || !slices.Contains(environment, own) || slices.Contains(environment, "GOPATH="+workspace) {
		t.Fatal("saved module locations are wrong", environment)
	}
	t.Setenv("GOENV", file)
	t.Setenv("GOMODCACHE", "")
	data, err := run(t.Context(), Options{Dir: dir, Timeout: 30 * time.Second}, tool, "env", "GOMODCACHE")
	if err != nil || strings.TrimSpace(string(data)) != cache {
		t.Fatalf("offline probe reads module cache %q, want %q: %v", data, cache, err)
	}
}

func TestDoctorProcessTimeoutAndOutputBound(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"hang", "large", "ok"} {
		t.Run(mode, func(t *testing.T) {
			// Race-instrumented binaries allow a grace period before normal exit.
			// Keep the hanging process's deadline short while allowing that grace
			// for success/output-limit cases; production options are unchanged.
			timeout := 3 * time.Second
			if mode == "hang" {
				timeout = time.Second
			}
			started := time.Now()
			data, err := run(t.Context(), Options{Dir: t.TempDir(), Timeout: timeout}, binary, "-test.run=^TestDoctorProcessHelper$", "--", mode)
			if time.Since(started) > timeout+3*time.Second {
				t.Fatal("doctor process exceeded timeout and wait bound")
			}
			if mode == "ok" {
				if err != nil || !strings.Contains(string(data), "doctor-helper") {
					t.Fatal("normal process result lost", err)
				}
			} else if err == nil {
				t.Fatal("invalid process result passed")
			}
			if mode == "hang" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("process deadline lost", err)
			}
		})
	}
}
func TestDoctorProcessHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "hang":
		time.Sleep(time.Minute)
	case "large":
		fmt.Print(strings.Repeat("x", maxOutputBytes+1))
	case "ok":
		fmt.Print("doctor-helper")
	}
}
