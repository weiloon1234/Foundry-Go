package generate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/publication"
)

func TestRecoveryAfterForcedProcessTermination(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("advisory recovery adapter not implemented on this OS")
	}
	for _, scenario := range []struct {
		after     int
		automatic bool
	}{{1, false}, {2, false}, {1, true}} {
		t.Run(fmt.Sprint(scenario), func(t *testing.T) {
			t.Parallel()
			dir := fixture(t, sampleSource)
			if _, err := Generate(t.Context(), Options{Dir: dir}); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(dir, "user_foundry.gen.go"), 0604); err != nil {
				t.Fatal(err)
			}
			before := generatedSnapshot(t, dir)
			write(t, dir, "models.go", strings.Replace(sampleSource, "Name string;", "Name string; Age int;", 1))
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPublicationCrashHelper$", "--", "--generate-crash", dir, strconv.Itoa(scenario.after))
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			line, err := bufio.NewReader(output).ReadString('\n')
			if err != nil || line != "ready\n" {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("crash helper: %q %v", line, err)
			}
			// Recovery must reject an active publisher, even after a file is visible.
			if _, err := publication.Recover(t.Context(), dir); err == nil {
				t.Fatal("recovery entered an active publisher")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil {
				t.Fatal("helper was not terminated")
			}
			interrupted := generatedSnapshot(t, dir)
			if _, err := Generate(t.Context(), Options{Dir: dir, Check: true}); err == nil {
				t.Fatal("check accepted interrupted publication")
			}
			if !reflect.DeepEqual(interrupted, generatedSnapshot(t, dir)) {
				t.Fatal("check performed recovery")
			}
			if scenario.automatic {
				if _, err := Generate(t.Context(), Options{Dir: dir}); err != nil {
					t.Fatal(err)
				}
				if _, err := Generate(t.Context(), Options{Dir: dir, Check: true}); err != nil {
					t.Fatal(err)
				}
			} else {
				recovery, err := publication.Recover(t.Context(), dir)
				if err != nil {
					t.Fatal(err)
				}
				if scenario.after == 1 {
					if !recovery.RolledBack || !reflect.DeepEqual(before, generatedSnapshot(t, dir)) {
						t.Fatalf("incomplete set was not restored: %+v", recovery)
					}
				} else {
					if !recovery.Kept {
						t.Fatalf("complete set was not retained: %+v", recovery)
					}
					if _, err := Generate(t.Context(), Options{Dir: dir, Check: true}); err != nil {
						t.Fatal(err)
					}
				}
			}
			info, err := os.Stat(filepath.Join(dir, "user_foundry.gen.go"))
			if err != nil || info.Mode().Perm() != 0604 {
				t.Fatalf("file mode not preserved: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dir, publication.LockName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("recovery retained unfinished staging")
			}
		})
	}
}

func TestPublicationCrashHelper(t *testing.T) {
	if len(os.Args) < 4 || (os.Args[len(os.Args)-3] != "--generate-crash" && os.Args[len(os.Args)-3] != "--generate-graph-crash") {
		return
	}
	dir := os.Args[len(os.Args)-2]
	after, err := strconv.Atoi(os.Args[len(os.Args)-1])
	if err != nil {
		t.Fatal(err)
	}
	g, err := listGraph(t.Context(), dir, os.Args[len(os.Args)-3] == "--generate-graph-crash")
	if err != nil {
		t.Fatal(err)
	}
	writes, err := g.prepare(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = publication.Publish(t.Context(), g.root, publicationWrites(writes), g.checkSourceTree, func(from, to string) error {
		err := os.Rename(from, to)
		if err != nil {
			return err
		}
		calls++
		if calls == after {
			fmt.Fprintln(os.Stdout, "ready")
			time.Sleep(time.Minute)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Fatal("helper reached end without forced termination")
}

func TestRecoveryPreservesUnsupportedJournals(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("recovery adapter unavailable")
	}
	for _, data := range []string{
		`{"version":1,"guards":["."],"files":{"models.go":{}}}`,
		`{"version":8,"guards":["."],"files":{"models_foundry.gen.go":{}}}`,
		`{"version":999,"guards":["."],"files":{"models.go":{}}}`,
		`{"version":2,"guards":["."],"files":{"models.go":{}},"unknown":true}`,
	} {
		dir := fixture(t, "package sample\ntype User struct{ Email string }\n")
		before := snapshotFile(t, dir, "models.go")
		staging := filepath.Join(dir, publication.LockName)
		if err := os.Mkdir(staging, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(staging, "journal.json")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		backup := filepath.Join(staging, "original")
		if err := os.WriteFile(backup, []byte("staged original"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, run := range []func() error{
			func() error { _, err := publication.Recover(t.Context(), dir); return err },
			func() error { _, err := Generate(t.Context(), Options{Dir: dir}); return err },
			func() error { _, err := Generate(t.Context(), Options{Dir: dir, Check: true}); return err },
		} {
			if err := run(); err == nil {
				t.Fatal("unsupported journal accepted")
			}
			if publication.State(snapshotFile(t, dir, "models.go")) != publication.State(before) {
				t.Fatal("source changed")
			}
			for name, want := range map[string]string{path: data, backup: "staged original"} {
				got, err := os.ReadFile(name)
				if err != nil || string(got) != want {
					t.Fatalf("staging changed: %s: %v", name, err)
				}
			}
		}
	}
}
