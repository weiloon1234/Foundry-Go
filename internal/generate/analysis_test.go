package generate

import (
	"context"
	"errors"
	"fmt"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnalysisLoadsTestVariantsAndBodies(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\nfunc Value() int { return 1 }\n")
	for name, source := range map[string]string{
		"local_test.go": "package sample\nfunc OnlyInTests() int { return Value() }\n",
		// Only the test variant of the package declares OnlyInTests.
		"external_test.go": "package sample_test\nimport sample \"foundry.test/generator\"\nfunc external() int { return sample.OnlyInTests() }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	packages, err := LoadAnalysis(t.Context(), dir, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, p := range packages {
		for identifier, object := range p.TypesInfo.Defs {
			if object != nil {
				found[identifier.Name] = true
			}
		}
	}
	for _, name := range []string{"Value", "OnlyInTests", "external"} {
		if !found[name] {
			t.Errorf("analysis omitted %s", name)
		}
	}
}

// analysisModule writes a module that needs no framework package.
func analysisModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "go.mod", "module example.org/app\n\ngo 1.25\n")
	for name, source := range files {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, source)
	}
	return dir
}

// The module of a consumer is checked from its source. Compiling it first made a
// check after an edit take many times longer and filled the Go build cache.
func TestAnalysisCompilesNoPackageOfTheModule(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses a POSIX shell")
	}
	// The time makes the sources new to the build cache in every run.
	unique := fmt.Sprintf("const Unique = %d\n", time.Now().UnixNano())
	dir := analysisModule(t, map[string]string{
		"a/a.go":      "package a\n" + unique,
		"a/a_test.go": "package a\nconst OnlyInTests = Unique\n",
		"b/b.go":      "package b\nimport \"example.org/app/a\"\nconst B = a.Unique\n",
		"b/b_test.go": "package b_test\nimport (\"testing\"; \"example.org/app/b\")\nfunc TestB(t *testing.T) { _ = b.B }\n",
	})
	log := filepath.Join(t.TempDir(), "compiled")
	tool := filepath.Join(t.TempDir(), "toolexec")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "-toolexec="+tool)
	// ./b selects one package only, so that a is a dependency of the selection.
	for _, pattern := range []string{"./...", "./b"} {
		if _, err := LoadAnalysis(t.Context(), dir, []string{pattern}); err != nil {
			t.Fatal(err)
		}
	}
	commands, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("the toolexec command recorded nothing: %v", err)
	}
	if found := regexp.MustCompile(`-p example\.org/app\S*`).FindAll(commands, -1); len(found) != 0 {
		t.Fatalf("the check compiled packages of the module: %s", found)
	}
}

func TestAnalysisReportsEveryTypeError(t *testing.T) {
	t.Parallel()
	lib := map[string]string{
		"go.mod":     "module example.org/app\n\ngo 1.25\n\nrequire example.org/lib v0.0.0\n\nreplace example.org/lib => ./lib\n",
		"lib/go.mod": "module example.org/lib\n\ngo 1.25\n",
		"lib/lib.go": "package lib\n\nvar L int = \"lib\"\n",
		"uses/u.go":  "package uses\n\nimport \"example.org/lib\"\n\nvar U string = lib.L\n",
		"own/o.go":   "package own\n\nvar O int = \"own\"\n",
	}
	for _, test := range []struct {
		name  string
		files map[string]string
		// want holds the lines of the error, or only the place when it ends in a colon.
		want []string
	}{
		{"every package and error in source order", map[string]string{
			"a/a.go":      "package a\n\nfunc A() int { return \"x\" }\n\nvar B int = missing + missing\n",
			"b/b.go":      "package b\n\nimport \"os\"\n\nfunc F() { unused := 1 }\n",
			"same/one.go": "package same\n\ntype T struct{}\n",
			"same/two.go": "package same\n\ntype T struct{}\n",
		}, []string{
			"# example.org/app/a", "a/a.go:3:23:", "a/a.go:5:13:",
			"# example.org/app/b", "b/b.go:3:8:", "b/b.go:5:12:",
			"# example.org/app/same", "same/two.go:3:6:", "\tsame/one.go:3:6:",
		}},
		{"dependents repeat no error", map[string]string{
			"a/a.go":        "package a\n\nfunc A() int { return missing }\n",
			"a/in_test.go":  "package a\n\nvar s string = A()\n",
			"a/out_test.go": "package a_test\n\nimport \"example.org/app/a\"\n\nvar s string = a.A()\n",
			"b/b.go":        "package b\n\nimport \"example.org/app/a\"\n\nvar B string = a.A()\n",
		}, []string{"# example.org/app/a", "a/a.go:3:23:", "# example.org/app/a [example.org/app/a.test]", "a/in_test.go:3:16:"}},
		{"tests", map[string]string{
			"a/a.go":      "package a\n\nconst A = 1\n",
			"a/a_test.go": "package a_test\n\nimport \"example.org/app/a\"\n\nvar s string = a.A\n",
		}, []string{"# example.org/app/a_test [example.org/app/a.test]", "a/a_test.go:5:16:"}},
		{"a command that is named like a test binary", map[string]string{
			"cmd/app.test/main.go":      "package main\n\nfunc main() { var x int = \"text\"; _ = x }\n",
			"cmd/app.test/main_test.go": "package main\n\nconst inTest = 1\n",
		}, []string{"# example.org/app/cmd/app.test", "cmd/app.test/main.go:3:27:"}},
		{"syntax", map[string]string{
			"a/a.go": "package a\n\nfunc A() { x := }\n",
			"a/b.go": "package a\n\nfunc B() { y := }\n",
		}, []string{"# example.org/app/a", "a/a.go:3:17:", "a/b.go:3:17:"}},
		{"language version of the module", map[string]string{
			"go.mod": "module example.org/app\n\ngo 1.21\n",
			"a/a.go": "package a\n\nfunc A() {\n\tfor range 3 {\n\t}\n}\n",
		}, []string{"# example.org/app/a", "a/a.go:4:12:"}},
		{"an import that is not found", map[string]string{
			"a/a.go": "package a\n\nimport \"example.org/absent/x\"\n\nvar A string = x.X\n",
			"b/b.go": "package b\n\nvar B int = \"b\"\n",
			"c/c.go": "package c\n\nimport (\n\t\"example.org/app/a\"\n\t\"example.org/app/absent\"\n)\n\nvar C int = a.A + absent.C\n",
		}, []string{"a/a.go:3:8:", "c/c.go:5:2:", "# example.org/app/b", "b/b.go:3:13:"}},
		{"a package that has only tests", map[string]string{
			"a/a_test.go":   "package a\n\nconst A = 1\n",
			"b/b.go":        "package b\n\nimport \"example.org/app/a\"\n\nconst B = a.A\n",
			"go.mod":        lib["go.mod"],
			"lib/go.mod":    lib["lib/go.mod"],
			"lib/l_test.go": "package lib\n\nconst L = 1\n",
			"uses/u.go":     lib["uses/u.go"],
		}, []string{
			"# example.org/app/b", "b/b.go:3:8: could not import example.org/app/a (no non-test Go files in example.org/app/a)",
			"# example.org/app/uses", "uses/u.go:3:8: could not import example.org/lib (no non-test Go files in example.org/lib)",
		}},
		{"an import that a package outside the module does not find", map[string]string{
			"go.mod":     lib["go.mod"],
			"lib/go.mod": lib["lib/go.mod"],
			"lib/lib.go": "package lib\n\nimport \"example.org/absent\"\n\nvar L = absent.L\n",
			"uses/u.go":  lib["uses/u.go"],
			"own/o.go":   lib["own/o.go"],
		}, []string{"lib/lib.go:3:8:", "# example.org/app/own", "own/o.go:3:13:"}},
		{"a package outside the module", lib, []string{"# example.org/lib", "lib/lib.go:3:13:", "# example.org/app/own", "own/o.go:3:13:"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			packages, err := LoadAnalysis(t.Context(), analysisModule(t, test.files), nil)
			if err == nil || packages != nil {
				t.Fatalf("packages %v, error %v", packages, err)
			}
			text, ok := strings.CutPrefix(err.Error(), "load consumer Go packages: ")
			text = strings.TrimPrefix(text, "exit status 1: ")
			if !ok || !slices.EqualFunc(strings.Split(text, "\n"), test.want, func(line, want string) bool {
				return line == want || strings.HasSuffix(want, ":") && strings.HasPrefix(line, want)
			}) {
				t.Fatalf("error:\n%v\nwant %q", err, test.want)
			}
		})
	}
}

// Go gives a package other files, other imports or a second identity in these cases.
func TestAnalysisFollowsGoPackageSelection(t *testing.T) {
	const a = "package a\n\ntype T struct{ N int }\n"
	// lib is outside the module and returns to it: a.T must stay one type.
	cycle := map[string]string{
		"lib/go.mod":    "module example.org/lib\n\ngo 1.25\n\nrequire example.org/app v0.0.0\n",
		"lib/lib.go":    "package lib\n\nimport \"example.org/app/a\"\n\nfunc N(t a.T) int { return t.N }\n",
		"a/a.go":        a,
		"a/in_test.go":  "package a\n\nfunc OnlyInTests() T { return T{} }\n",
		"a/out_test.go": "package a_test\n\nimport (\n\t\"example.org/app/a\"\n\t\"example.org/lib\"\n)\n\nvar n = lib.N(a.OnlyInTests())\n",
		"c/c.go":        "package c\n\nimport (\n\t\"example.org/app/a\"\n\t\"example.org/lib\"\n)\n\nvar N = lib.N(a.T{})\n",
	}
	requiresLib := "module example.org/app\n\ngo 1.25\n\nrequire example.org/lib v0.0.0\n"
	replaced := map[string]string{"go.mod": requiresLib + "\nreplace example.org/lib => ./lib\n"}
	workspace := map[string]string{"go.mod": requiresLib, "go.work": "go 1.25\n\nuse (\n\t.\n\t./lib\n)\n"}
	for name, source := range cycle {
		replaced[name], workspace[name] = source, source
	}
	cyclePaths := []string{"example.org/app/a", "example.org/app/c", "example.org/app/a", "example.org/app/a_test"}
	for _, test := range []struct {
		name    string
		files   map[string]string
		prepare func(t *testing.T, dir string)
		want    []string
	}{
		{"a test variant that a dependency of the test imports", map[string]string{
			"a/a.go":        a,
			"a/in_test.go":  "package a\n\nfunc OnlyInTests() T { return T{} }\n",
			"b/b.go":        "package b\n\nimport \"example.org/app/a\"\n\nfunc N(t a.T) int { return t.N }\n",
			"a/out_test.go": "package a_test\n\nimport (\n\t\"example.org/app/a\"\n\t\"example.org/app/b\"\n)\n\nvar n = b.N(a.OnlyInTests())\n",
		}, nil, []string{"example.org/app/a", "example.org/app/b", "example.org/app/a", "example.org/app/a_test"}},
		{"a replaced module that imports the module", replaced, nil, cyclePaths},
		{"a workspace module that imports the module", workspace, func(t *testing.T, dir string) {
			t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
		}, cyclePaths},
		{"a vendored module", map[string]string{
			"go.mod":     replaced["go.mod"],
			"lib/go.mod": "module example.org/lib\n\ngo 1.25\n",
			"lib/lib.go": "package lib\n\nconst L = 1\n",
			"a/a.go":     "package a\n\nimport \"example.org/lib\"\n\nvar V int = lib.L\n",
		}, func(t *testing.T, dir string) {
			command := exec.CommandContext(t.Context(), "go", "mod", "vendor")
			command.Dir = dir
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("go mod vendor: %v\n%s", err, output)
			}
		}, []string{"example.org/app/a"}},
		{"build tags", map[string]string{
			"a/a.go":   "package a\n\nvar V int = selected\n",
			"a/on.go":  "//go:build special\n\npackage a\n\nconst selected = 1\n",
			"a/off.go": "//go:build !special\n\npackage a\n\nconst selected = \"\"\n",
		}, func(t *testing.T, _ string) { t.Setenv("GOFLAGS", "-tags=special") }, []string{"example.org/app/a"}},
		{"a profile of a main package", map[string]string{
			"a/a.go":              "package a\n\nimport \"strings\"\n\nfunc A() string { return strings.ToUpper(\"a\") }\n",
			"cmd/one/main.go":     "package main\n\nimport \"example.org/app/a\"\n\nfunc main() { println(a.A()) }\n",
			"cmd/one/default.pgo": "",
			"cmd/two/main.go":     "package main\n\nimport \"example.org/app/a\"\n\nfunc main() { println(a.A()) }\n",
		}, nil, []string{"example.org/app/a", "example.org/app/cmd/one", "example.org/app/cmd/two"}},
		{"cgo", map[string]string{
			"a/a.go": "package a\n\n// int two(void) { return 2; }\nimport \"C\"\n\nfunc Two() int { return int(C.two()) }\n",
			"b/b.go": "package b\n\nimport \"example.org/app/a\"\n\nvar B int = a.Two()\n",
		}, func(t *testing.T, _ string) { requireCgo(t) }, []string{"example.org/app/a", "example.org/app/b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := analysisModule(t, test.files)
			if test.prepare != nil {
				test.prepare(t, dir)
			}
			packages, err := LoadAnalysis(t.Context(), dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, pkg := range packages {
				got = append(got, pkg.Types.Path())
				// A check completes a package that it knows only by name.
				for _, imported := range pkg.Types.Imports() {
					if again, err := pkg.Importer.Import(imported.Path()); imported != types.Unsafe && (err != nil || again != imported) {
						t.Errorf("%s imports %s as %p; its importer returns %p: %v", pkg.Types.Path(), imported.Path(), imported, again, err)
					}
				}
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("packages %q, want %q", got, test.want)
			}
		})
	}
}

// The whole application has the other modules of its workspace, but not those
// that it only requires. The directory can be any of the module.
func TestLoadModuleCoversTheWorkspace(t *testing.T) {
	const module = "module example.org/app\n\ngo 1.25\n\nrequire example.org/dep v0.0.0\n\nreplace example.org/dep => ./dep\n"
	const replace = module + "\nrequire example.org/lib v0.0.0\n\nreplace example.org/lib => ./lib\n"
	for _, test := range []struct {
		name, module string
		workspace    bool
		vendor       bool
		want         []string
	}{
		{name: "a workspace", module: module, workspace: true, want: []string{"example.org/lib", "example.org/app/a", "example.org/app/b", "example.org/lib/other"}},
		{name: "a replaced module", module: replace, want: []string{"example.org/app/a", "example.org/app/b"}},
		{name: "a vendored module", module: replace, vendor: true, want: []string{"example.org/app/a", "example.org/app/b"}},
		{name: "a vendored workspace", module: module, workspace: true, vendor: true, want: []string{"example.org/lib", "example.org/app/a", "example.org/app/b", "example.org/lib/other"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := map[string]string{
				"go.mod":             test.module,
				"a/a.go":             "package a\n\nimport (\n\t\"example.org/dep\"\n\t\"example.org/lib\"\n)\n\nvar N int = lib.N + dep.N\n",
				"a/a_test.go":        "package a_test\n",
				"b/b.go":             "package b\n",
				"dep/go.mod":         "module example.org/dep\n\ngo 1.25\n",
				"dep/dep.go":         "package dep\n\nconst N = 1\n",
				"lib/go.mod":         "module example.org/lib\n\ngo 1.25\n",
				"lib/lib.go":         "package lib\n\nconst N = 1\n",
				"lib/other/other.go": "package other\n",
			}
			if test.workspace {
				files["go.work"] = "go 1.25\n\nuse (\n\t.\n\t./lib\n)\n"
			}
			dir := analysisModule(t, files)
			if test.workspace {
				t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
			}
			if test.vendor {
				scope := "mod"
				if test.workspace {
					scope = "work"
				}
				if _, err := goOutput(t.Context(), dir, scope, "vendor"); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(dir, "vendor", "example.org", "dep")); err != nil {
					t.Fatal(err)
				}
			}
			packages, err := LoadModule(t.Context(), filepath.Join(dir, "b"))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, pkg := range packages {
				got = append(got, pkg.Types.Path())
			}
			slices.Sort(got)
			slices.Sort(test.want)
			if !slices.Equal(got, test.want) {
				t.Fatalf("packages %q, want %q", got, test.want)
			}
		})
	}
}

func requireCgo(t *testing.T) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "go", "env", "CGO_ENABLED").Output()
	if err != nil || strings.TrimSpace(string(output)) != "1" {
		t.Skipf("cgo is not available: %v", err)
	}
}

// Go lists no package when cgo cannot translate one of them.
func TestAnalysisChecksPackagesBesideBrokenC(t *testing.T) {
	t.Parallel()
	requireCgo(t)
	dir := analysisModule(t, map[string]string{
		"a/a.go": "package a\n\n// int two(void) { return missing; }\nimport \"C\"\n\nfunc Two() int { return int(C.two()) }\n",
		"b/b.go": "package b\n\nimport \"example.org/app/a\"\n\nvar B string = a.Two()\n",
		"c/c.go": "package c\n\nvar C int = \"c\"\n",
	})
	_, err := LoadAnalysis(t.Context(), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "a/a.go:3:") || !strings.Contains(err.Error(), "\n# example.org/app/c\nc/c.go:3:13:") || strings.Contains(err.Error(), "b/b.go") {
		t.Fatalf("error = %v", err)
	}
}

// Loading reads no embedded file, but a build of the project needs all of them.
func TestAnalysisRefusesAMissingEmbeddedFile(t *testing.T) {
	t.Parallel()
	dir := analysisModule(t, map[string]string{"a/a.go": "package a\n\nimport _ \"embed\"\n\n//go:embed text.txt\nvar Text string\n"})
	if _, err := LoadAnalysis(t.Context(), dir, nil); err == nil || !strings.Contains(err.Error(), "a/a.go:5:12: pattern text.txt: no matching files found") {
		t.Fatalf("error = %v", err)
	}
	write(t, filepath.Join(dir, "a"), "text.txt", "text")
	if _, err := LoadAnalysis(t.Context(), dir, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAnalysisCancellation(t *testing.T) {
	t.Parallel()
	dir := fixture(t, "package sample\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := LoadAnalysis(ctx, dir, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	expired, cancelDeadline := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelDeadline()
	if _, err := LoadAnalysis(expired, dir, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	g := &packageGraph{root: dir}
	if err := g.goList(expired, []string{"list", "."}, func(listedPackage) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestAnalysisDeadlineKillsGoCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses a POSIX shell")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nprintf started > started\nexec /bin/sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, command := range []string{"go list", "go mod edit"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example/timeout\n"), 0600); err != nil {
				t.Fatal(err)
			}
			// The deadline fires once the command has started, so a slow
			// process start cannot be mistaken for a missing kill.
			started := filepath.Join(dir, "started")
			ctx := &deadlineOnDemand{Context: t.Context(), done: make(chan struct{})}
			go func() {
				defer close(ctx.done)
				for limit := time.Now().Add(time.Minute); time.Now().Before(limit); time.Sleep(5 * time.Millisecond) {
					if _, err := os.Stat(started); err == nil {
						return
					}
				}
			}()
			var err error
			if command == "go list" {
				g := &packageGraph{root: dir}
				err = g.goList(ctx, []string{"list", "."}, func(listedPackage) {})
			} else {
				_, err = loadModuleScope(ctx, dir)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("killed command must preserve deadline: %v", err)
			}
			if _, err := os.Stat(started); err != nil {
				t.Fatalf("command never started: %v", err)
			}
		})
	}
}

// deadlineOnDemand reports an expired deadline once the test closes done.
type deadlineOnDemand struct {
	context.Context
	done chan struct{}
}

func (c *deadlineOnDemand) Done() <-chan struct{} { return c.done }

func (c *deadlineOnDemand) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
