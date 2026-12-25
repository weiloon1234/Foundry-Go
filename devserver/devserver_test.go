package devserver

import (
	"bufio"
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestWatchedFilesTrackServerInputsOnly(t *testing.T) {
	// Glob metacharacters in the project path must not hide config/*.toml.
	root := filepath.Join(t.TempDir(), "app[1]")
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files := []string{
		"portals.go",
		"portals_test.go",
		"cmd/artisan/main.go",
		"internal/portals/portals.go",
		"internal/portals/portals_test.go",
		"internal/.cache/skip.go",
		"internal/node_modules/skip.go",
		"internal/testdata/skip.go",
		"internal/vendor/skip.go",
		"web/portals/admin/portal.json",
		"web/portals/admin/src/main.go",
		"web/portals/admin/src/App.tsx",
		"go.mod",
		"go.sum",
		"config/app.toml",
		"local.env",
		"README.md",
	}
	for _, name := range files {
		write(name, "content-a")
	}

	envFile := filepath.Join(root, "local.env")
	extraWatched := []string{"config/*.toml", "web/portals/*/portal.json", envFile}
	w := newWatcher(root, extraWatched)
	before := w.snapshot()

	expectedWatched := []string{
		"portals.go",
		"cmd/artisan/main.go",
		"internal/portals/portals.go",
		"web/portals/admin/portal.json",
		"go.mod",
		"go.sum",
		"config/app.toml",
		"local.env",
	}

	for _, name := range expectedWatched {
		target := filepath.Join(root, filepath.FromSlash(name))
		if _, ok := before[target]; !ok {
			t.Fatalf("%s (%s) is not watched in snapshot: %v", name, target, before)
		}
	}
	if len(before) != len(expectedWatched) {
		t.Fatalf("watched %d files, want %d: %v", len(before), len(expectedWatched), before)
	}

	// Unwatched modifications must NOT trigger a change.
	write("web/portals/admin/src/main.go", "changed")
	write("web/portals/admin/src/App.tsx", "changed")
	write("portals_test.go", "changed")
	write("internal/portals/portals_test.go", "changed")
	write("internal/.cache/skip.go", "changed")
	write("internal/node_modules/skip.go", "changed")
	write("internal/testdata/skip.go", "changed")
	write("internal/vendor/skip.go", "changed")
	write("README.md", "changed")

	if !maps.Equal(before, w.snapshot()) {
		t.Fatal("changes outside the server inputs triggered a rebuild")
	}

	// Watched modifications MUST trigger a change.
	for _, input := range []string{"internal/portals/portals.go", "portals.go", "web/portals/admin/portal.json", "config/app.toml"} {
		snapshot := w.snapshot()
		write(input, "changed again")
		if maps.Equal(snapshot, w.snapshot()) {
			t.Fatalf("a change to %s was not detected", input)
		}
	}
}

func TestWatchedFilesSupportsGlobsAndDirectories(t *testing.T) {
	root := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("main.go", "package main")
	write("go.mod", "module test")
	write("templates/email.html", "<h1>Hello</h1>")
	write("templates/sub/nested.html", "<p>Nested</p>")
	write("assets/style.css", "body {}")

	// Extra includes a directory ("templates") and a relative glob ("assets/*.css").
	w := newWatcher(root, []string{"templates", "assets/*.css"})
	snapshot := w.snapshot()

	for _, name := range []string{"main.go", "go.mod", "templates/email.html", "templates/sub/nested.html", "assets/style.css"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if _, ok := snapshot[path]; !ok {
			t.Fatalf("file %s (%s) was not included in snapshot", name, path)
		}
	}
}

func TestPrefixWriterKeepsLinesWhole(t *testing.T) {
	var mu sync.Mutex
	var out bytes.Buffer
	vite := newPrefixWriter(&mu, &out, "[admin] ")
	server := newPrefixWriter(&mu, &out, "[server] ")

	writes := []struct {
		w    *prefixWriter
		text string
	}{
		{vite, "ready "},
		{server, "listening\n"},
		{vite, "in 90 ms\nhmr"},
		{vite, " update\n"},
	}

	for _, wr := range writes {
		if _, err := wr.w.Write([]byte(wr.text)); err != nil {
			t.Fatal(err)
		}
	}

	want := "[server] listening\n[admin] ready in 90 ms\n[admin] hmr update\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestBuildArgsPreserveCompilerFlags(t *testing.T) {
	for _, test := range []struct {
		name     string
		goFlags  string
		preserve bool
	}{
		{"empty", "", false},
		{"other flags", "-trimpath -tags=dev", false},
		{"unrelated value", "-ldflags=-X=main.flag=-gcflags", false},
		{"prefix only", "-gcflags-extra=value", false},
		{"single dash field", "-trimpath -gcflags all=-d=checkptr=2", true},
		{"single dash equals", "-gcflags=all=-d=checkptr=2 -trimpath", true},
		{"double dash field", "--gcflags all=-d=checkptr=2", true},
		{"double dash equals", "--gcflags=all=-d=checkptr=2", true},
		{"empty value", "-gcflags=", true},
		{"single quoted entry", "-trimpath '-gcflags=all=-d=checkptr=2 -l'", true},
		{"double quoted entry", "\"-gcflags=all=-d=checkptr=2 -l\" -trimpath", true},
		{"quoted other flag", "'-ldflags=-X main.name=-gcflags'", false},
		{"whitespace", " \t-trimpath\n--gcflags=all=-d=checkptr=2  ", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := devServer{binary: "bin/dev-server", target: "./cmd/server"}
			want := []string{"build"}
			if !test.preserve {
				want = append(want, "-gcflags=all=-dwarf=false")
			}
			want = append(want, "-ldflags=-w", "-o", server.binary, server.target)
			if got := server.buildArgs(test.goFlags); !slices.Equal(got, want) {
				t.Fatalf("build args = %q, want %q", got, want)
			}
		})
	}
}

func TestRebuildBuildCommandCompilerFlags(t *testing.T) {
	for _, test := range []struct {
		name          string
		goFlags       string
		compilerFlags string
	}{
		{"default", "-trimpath", "all=-dwarf=false"},
		{"caller flags", "-trimpath -gcflags=all=-d=checkptr=2", "all=-d=checkptr=2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("GOFLAGS", test.goFlags)
			root := t.TempDir()
			write := func(name, content string) {
				t.Helper()
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			write("go.mod", "module test-app\n\ngo 1.24\n")
			write("cmd/server/main.go", "package main\n\nimport \"time\"\n\nfunc main() { for { time.Sleep(time.Hour) } }\n")

			var status bytes.Buffer
			var output bytes.Buffer

			server := devServer{
				root:    root,
				binary:  filepath.Join(root, "bin", "dev-server"),
				target:  "./cmd/server",
				status:  &status,
				output:  &output,
				watcher: newWatcher(root, nil),
				opts:    Options{Root: root},
			}

			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()

			server.rebuild(ctx)
			defer server.stop()

			if !server.running() {
				t.Fatalf("rebuilt server is not running; status: %q; output: %q", status.String(), output.String())
			}
			if _, err := os.Stat(server.binary); err != nil {
				t.Fatalf("expected binary at %s, error: %v", server.binary, err)
			}
			info, err := buildinfo.ReadFile(server.binary)
			if err != nil {
				t.Fatal(err)
			}
			settings := make(map[string]string)
			for _, setting := range info.Settings {
				settings[setting.Key] = setting.Value
			}
			if settings["-gcflags"] != test.compilerFlags {
				t.Fatalf("build settings = %v, want gcflags %q", settings, test.compilerFlags)
			}
		})
	}
}

type lockedOutput struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (o *lockedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.Write(p)
}
func (o *lockedOutput) String() string { o.mu.Lock(); defer o.mu.Unlock(); return o.buffer.String() }

// Binary is the path where the built executable is placed. A relative name is
// built under Root and must launch that built file, never a same-named command
// resolved through PATH.
func TestRebuildLaunchesRelativeBinaryBuiltUnderRoot(t *testing.T) {
	t.Setenv("GOFLAGS", "-trimpath")
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":             "module test-app\n\ngo 1.24\n",
		"cmd/server/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"time\"\n)\n\nfunc main() { fmt.Println(\"fresh-build-marker\"); for { time.Sleep(time.Hour) } }\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	opts, err := Options{Root: root, Target: "./cmd/server", Binary: "dev-binary"}.Validate()
	if err != nil {
		t.Fatal(err)
	}
	var status bytes.Buffer
	var output lockedOutput
	server := devServer{root: opts.Root, binary: opts.Binary, target: opts.Target, status: &status, output: &output, watcher: newWatcher(root, nil), opts: opts}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	server.rebuild(ctx)
	defer server.stop()
	if !server.running() {
		t.Fatalf("relative binary %q did not launch; status: %q", opts.Binary, status.String())
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(output.String(), "fresh-build-marker"); {
		if time.Now().After(deadline) {
			t.Fatalf("launched process was not the freshly built binary; output: %q", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRebuildPreservesPreviousServerOnFailure(t *testing.T) {
	root := t.TempDir()
	var status bytes.Buffer
	var output bytes.Buffer

	server := devServer{
		root:    root,
		binary:  filepath.Join(root, "bin", "dev-server"),
		target:  "./nonexistent-package",
		status:  &status,
		output:  &output,
		watcher: newWatcher(root, nil),
		opts:    Options{Root: root},
	}

	// Simulate an already-running server child.
	done := make(chan struct{})
	server.current = &runningServer{
		cancel: func() {},
		done:   done,
	}

	if !server.running() {
		t.Fatal("simulated server is not running")
	}

	server.rebuild(t.Context())

	// Because build failed, previous running server must be preserved.
	if !server.running() {
		t.Fatal("server stopped after failed rebuild; should keep running")
	}
	if !strings.Contains(status.String(), "the previous server keeps running") {
		t.Fatalf("status output %q did not report that the previous server keeps running", status.String())
	}
}

func TestServerExitReporting(t *testing.T) {
	var server devServer
	if server.running() {
		t.Fatal("no server started, yet one is reported running")
	}

	done := make(chan struct{})
	server.current = &runningServer{cancel: func() {}, done: done}
	if !server.running() {
		t.Fatal("started server is not reported running")
	}

	close(done)
	if server.running() {
		t.Fatal("exited server is still reported as running")
	}
}

type failingOutput chan struct{}

func (o failingOutput) Write([]byte) (int, error) {
	o <- struct{}{}
	return 0, errors.New("the disk is full")
}

// Only a closed pipe ends the loop. A status log that cannot be written must not
// stop a healthy server.
func TestRunContinuesAfterAnotherFailedWrite(t *testing.T) {
	for _, separate := range []bool{false, true} {
		t.Run(fmt.Sprintf("StatusWriter=%t", separate), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failing := make(failingOutput, 16)
			opts, streams := Options{Root: t.TempDir()}, cli.Streams{In: strings.NewReader(""), Out: io.Discard, Err: failing}
			if separate {
				opts.StatusWriter, streams.Err = failing, io.Discard
			}
			done := make(chan error, 1)
			go func() { done <- Run(ctx, opts, streams) }()
			// The greeting comes first. The failed build of the empty project is
			// reported only when the loop goes on.
			for range 2 {
				select {
				case <-failing:
				case err := <-done:
					t.Fatalf("Run ended after a failed write: %v", err)
				}
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want the end of its context", err)
			}
		})
	}
}

func TestOptionsValidationAndSnapshots(t *testing.T) {
	t.Run("empty root", func(t *testing.T) {
		_, err := (Options{}).Validate()
		if err == nil || !errors.Is(err, fault.Invalid) {
			t.Fatalf("got %v, want fault.Invalid", err)
		}
	})

	t.Run("non-existent root", func(t *testing.T) {
		_, err := (Options{Root: "/nonexistent/path/for/sure"}).Validate()
		if err == nil || !errors.Is(err, fault.Invalid) {
			t.Fatalf("got %v, want fault.Invalid", err)
		}
	})

	t.Run("defaults and snapshots", func(t *testing.T) {
		root := t.TempDir()
		origArgs := []string{"serve", "--config", "dev.toml"}
		origEnv := []string{"ENV=1"}
		origWatched := []string{"local.env"}
		origHelpers := []Helper{{Name: "vite", Executable: "npm", Args: []string{"run", "dev"}}}

		opts := Options{
			Root:    root,
			Args:    origArgs,
			Env:     origEnv,
			Watched: origWatched,
			Helpers: origHelpers,
		}

		v, err := opts.Validate()
		if err != nil {
			t.Fatalf("validate failed: %v", err)
		}

		if v.Target != "./cmd/artisan" {
			t.Fatalf("Target = %q, want ./cmd/artisan", v.Target)
		}
		if v.Binary != filepath.Join(v.Root, "bin", "dev-server") {
			t.Fatalf("Binary = %q, want %q", v.Binary, filepath.Join(v.Root, "bin", "dev-server"))
		}
		if v.PollInterval != DefaultPollInterval {
			t.Fatalf("PollInterval = %v", v.PollInterval)
		}
		if v.SettleInterval != DefaultSettleInterval {
			t.Fatalf("SettleInterval = %v", v.SettleInterval)
		}

		// Mutate original slices to ensure snapshots are independent.
		origArgs[0] = "mutated"
		origEnv[0] = "MUTATED=1"
		origWatched[0] = "mutated.env"
		origHelpers[0].Name = "mutated"

		if v.Args[0] == "mutated" {
			t.Fatal("Args slice was not cloned")
		}
		if v.Env[0] == "MUTATED=1" {
			t.Fatal("Env slice was not cloned")
		}
		if v.Watched[0] == "mutated.env" {
			t.Fatal("Watched slice was not cloned")
		}
		if v.Helpers[0].Name == "mutated" {
			t.Fatal("Helpers slice was not cloned")
		}
	})

	t.Run("invalid helper", func(t *testing.T) {
		root := t.TempDir()
		_, err := (Options{
			Root:    root,
			Helpers: []Helper{{Name: ""}},
		}).Validate()
		if err == nil || !errors.Is(err, fault.Invalid) {
			t.Fatalf("got %v, want fault.Invalid", err)
		}
	})
}

func TestRebuildRestartsCommandsWithTheServer(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd", "server"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"go.mod":             "module test-app\n\ngo 1.24\n",
		"cmd/server/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"time\"\n)\n\nfunc main() {\n\tfmt.Println(os.Args[1], os.Getenv(\"DEV_VALUE\"))\n\ttime.Sleep(time.Hour)\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(name)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reader, writer := io.Pipe()
	lines := make(chan string, 16)
	go func() {
		for scanner := bufio.NewScanner(reader); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	server := devServer{
		root: root, binary: filepath.Join(root, "bin", "dev-server"), target: "./cmd/server", args: []string{"serve"}, env: []string{"DEV_VALUE=shared"},
		status: io.Discard, output: writer, watcher: newWatcher(root, nil),
		opts:     Options{Root: root, Commands: []Command{{Name: "worker", Args: []string{"work"}}}},
		commands: []io.Writer{writer},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	defer writer.Close()
	defer server.stop()
	for range 2 {
		server.rebuild(ctx)
		var started []string
		for range 2 {
			select {
			case line := <-lines:
				started = append(started, line)
			case <-ctx.Done():
				t.Fatal("processes did not start", started)
			}
		}
		slices.Sort(started)
		if !slices.Equal(started, []string{"serve shared", "work shared"}) {
			t.Fatal(started)
		}
	}
}

func TestCommandsRequireANameAndArguments(t *testing.T) {
	for _, command := range []Command{{Name: "worker"}, {Args: []string{"work"}}} {
		if _, err := (Options{Root: t.TempDir(), Commands: []Command{command}}).Validate(); err == nil {
			t.Error("accepted", command)
		}
	}
}

// writeWatched writes a file at a slash-separated name below base.
func writeWatched(t *testing.T, base, name string) string {
	t.Helper()
	path := filepath.Join(base, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireWatched(t *testing.T, root string, extra []string, files ...string) {
	t.Helper()
	snapshot := newWatcher(root, extra).snapshot()
	got := slices.Sorted(maps.Keys(snapshot))
	slices.Sort(files)
	if !slices.Equal(got, files) {
		t.Fatalf("watched %q with %q, want %q", got, extra, files)
	}
}

func TestWatchedGlobsAcceptDotElementsAndLeaveTheRoot(t *testing.T) {
	base := t.TempDir()
	// Glob metacharacters in the project path must not break matching.
	root := filepath.Join(base, "app[1]")
	shared := writeWatched(t, base, "shared/app.toml")
	local := writeWatched(t, root, "config/a.toml")
	asset := writeWatched(t, root, "assets/style.css")

	requireWatched(t, root, []string{"../shared/*.toml", "./config/*.toml", "assets//*.css"}, shared, local, asset)
}

func TestWatchedNamedDirectoriesAreNotIgnored(t *testing.T) {
	// The temporary directory may sit behind a symlink; compare resolved paths.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	shared, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hidden := writeWatched(t, root, ".config/a.toml")
	writeWatched(t, root, ".config/.cache/skip.toml")
	fixture := writeWatched(t, root, "testdata/b.toml")
	linked := writeWatched(t, shared, "c.json")
	if err := os.Symlink(shared, filepath.Join(root, "contracts")); err != nil {
		t.Fatal(err)
	}
	app := writeWatched(t, root, "web/app/d.ts")
	writeWatched(t, root, "web/node_modules/skip.js")

	// A glob match keeps the ignored names; a literally named directory does not.
	requireWatched(t, root, []string{".config", "testdata", "contracts", "web/*"}, hidden, fixture, linked, app)
}
