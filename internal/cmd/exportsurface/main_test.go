package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/retirement"
)

func writeSource(t *testing.T, root, name, text string) {
	t.Helper()
	if err := write(root, name, []byte(text)); err != nil {
		t.Fatal(err)
	}
}

func ptr(s string) *string { return &s }

const emptyLedger = "{}\n"

func newRoot(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	writeSource(t, root, "go.mod", "module github.com/weiloon1234/Foundry-Go\n\ngo 1.22\n")
	writeSource(t, root, "kit/kit.go", source)
	writeSource(t, root, retirement.LedgerFile, emptyLedger)
	writeSource(t, root, retirement.ReleaseSurfaceFile, "# Recorded at release v0.69.0.\n")
	writeSource(t, root, retirement.ReleaseLedgerFile, "\n")
	return root
}

func TestGenerateCheckAndReleaseCycle(t *testing.T) {
	root := newRoot(t, "package kit\n\nfunc Keep() {}\nfunc Drop() {}\n")

	if err := run(root, "", true, nil); err == nil || !strings.Contains(err.Error(), "internal/retirement/exported-surface.txt: [surface-stale] the recorded exported API is stale") {
		t.Fatalf("a missing record must fail the check: %v", err)
	}
	// Record a release, then remove.
	if err := run(root, "", false, ptr("v0.70.0")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{retirement.SurfaceFile, retirement.ReleaseSurfaceFile, retirement.ReleaseLedgerFile} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Fatalf("release did not record %s: %v", name, err)
		}
	}
	release, _ := os.ReadFile(filepath.Join(root, retirement.ReleaseSurfaceFile))
	if !strings.HasPrefix(string(release), "# Recorded at release v0.70.0.\n") {
		t.Fatalf("release header: %q", release)
	}
	if err := run(root, "", true, nil); err != nil {
		t.Fatalf("a fresh record must pass: %v", err)
	}
	writeSource(t, root, "kit/kit.go", "package kit\n\nfunc Keep() {}\n")
	if err := run(root, "", true, nil); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("a changed API must make the record stale: %v", err)
	}
	err := run(root, "", false, nil)
	if err == nil || !strings.Contains(err.Error(), "kit.Drop (func) was removed since the previous release; add it to internal/retirement/denied.json") {
		t.Fatalf("generating must name the unledgered removal: %v", err)
	}
	if err := run(root, "", true, nil); err == nil || strings.Contains(err.Error(), "stale") {
		t.Fatalf("the regenerated record is fresh but the removal is still unledgered: %v", err)
	}
	// The ledger of the root decides, not the one built into the binary.
	writeSource(t, root, retirement.LedgerFile, `{"kit":[{"name":"Drop","noReplacement":true}]}`)
	if err := run(root, "", true, nil); err != nil {
		t.Fatalf("an entry in the root's own ledger covers the removal: %v", err)
	}
}

func TestReleaseRefusesWhileARemovalHasNoEntry(t *testing.T) {
	root := newRoot(t, "package kit\n\nfunc Keep() {}\nfunc Drop() {}\n")
	if err := run(root, "", false, ptr("v0.70.0")); err != nil {
		t.Fatal(err)
	}
	writeSource(t, root, "kit/kit.go", "package kit\n\nfunc Keep() {}\n")
	baseline, _ := os.ReadFile(filepath.Join(root, retirement.ReleaseSurfaceFile))
	err := run(root, "", false, ptr("v0.71.0"))
	if err == nil || !strings.Contains(err.Error(), "kit.Drop (func) was removed since the previous release") {
		t.Fatalf("a release must run the removal check first: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(root, retirement.ReleaseSurfaceFile))
	if string(after) != string(baseline) {
		t.Fatal("a refused release must not replace the baseline")
	}
	writeSource(t, root, retirement.LedgerFile, `{"kit":[{"name":"Drop","noReplacement":true}]}`)
	if err := run(root, "", false, ptr("v0.71.0")); err != nil {
		t.Fatalf("with the entry the release records: %v", err)
	}
	after, _ = os.ReadFile(filepath.Join(root, retirement.ReleaseSurfaceFile))
	if !strings.HasPrefix(string(after), "# Recorded at release v0.71.0.\n") {
		t.Fatalf("baseline header: %q", after)
	}
	names, _ := os.ReadFile(filepath.Join(root, retirement.ReleaseLedgerFile))
	if string(names) != "kit\tDrop\n" {
		t.Fatalf("the release records the root's ledger names: %q", names)
	}
}

func TestFlagsAreExclusiveAndTagIsValidated(t *testing.T) {
	root := newRoot(t, "package kit\n\nfunc Keep() {}\n")
	for name, call := range map[string]func() error{
		"check and out":       func() error { return run(root, filepath.Join(root, "x"), true, nil) },
		"check and release":   func() error { return run(root, "", true, ptr("v1.1.0")) },
		"check and empty tag": func() error { return run(root, "", true, ptr("")) },
		"out and release":     func() error { return run(root, filepath.Join(root, "x"), false, ptr("v1.1.0")) },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tag := range []string{"", "1.1.0", "v1.1", "v1.1.0-rc1", "v1.1.0\n# injected"} {
		if err := run(root, "", false, ptr(tag)); err == nil || !strings.Contains(err.Error(), "vMAJOR.MINOR.PATCH") {
			t.Errorf("tag %q: %v", tag, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, retirement.SurfaceFile)); err == nil {
		t.Fatal("a refused invocation must write nothing")
	}
}

func TestReleaseTagMustMatchTheModuleAndNotGoBack(t *testing.T) {
	const module = "github.com/weiloon1234/Foundry-Go"
	for _, test := range []struct {
		name, module, recorded, tag, want string
	}{
		{"v2 on the unsuffixed module", module, "v0.69.0", "v2.0.0", "--release v2.0.0: the module path " + module + " serves v0 and v1; a v2 release needs the module path " + module + "/v2"},
		{"v1 after v0", module, "v0.69.0", "v1.0.0", ""},
		{"v0 after v1", module, "v1.0.0", "v0.70.0", "v0.70.0 is lower than the recorded release v1.0.0"},
		{"v1 on a v2 module", module + "/v2", "v1.4.2", "v1.0.1", "--release v1.0.1: the module path " + module + "/v2 serves only v2; a v1 release needs the module path " + module},
		{"lower patch", module, "v1.2.3", "v1.2.2", "v1.2.2 is lower than the recorded release v1.2.3"},
		{"same tag", module, "v1.2.3", "v1.2.3", ""},
		{"v2 on a v2 module", module + "/v2", "v1.4.2", "v2.0.0", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := newRoot(t, "package kit\n\nfunc Keep() {}\n")
			writeSource(t, root, "go.mod", "module "+test.module+"\n\ngo 1.22\n")
			writeSource(t, root, retirement.ReleaseSurfaceFile, "# Recorded at release "+test.recorded+".\n")
			err := run(root, "", false, ptr(test.tag))
			if test.want == "" {
				if err != nil {
					t.Fatalf("accepted tag refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
			if _, statErr := os.Stat(filepath.Join(root, retirement.SurfaceFile)); statErr == nil {
				t.Fatal("a refused release must write nothing")
			}
		})
	}
}

func TestReleaseOnTheFirstStableLineAllowsLedgeredRemovalsOnce(t *testing.T) {
	root := newRoot(t, "package kit\n\nfunc Keep() {}\nfunc Extra() {}\n")
	writeSource(t, root, retirement.ReleaseSurfaceFile, "# Recorded at release v0.69.0.\nkit\tfunc\tDrop\t()\nkit\tfunc\tExtra\t()\nkit\tfunc\tKeep\t()\n")
	writeSource(t, root, retirement.LedgerFile, `{"kit":[{"name":"Drop","noReplacement":true},{"name":"Extra","noReplacement":true}]}`)
	if err := run(root, "", false, ptr("v1.0.0")); err != nil {
		t.Fatalf("the first v1 release follows the ledger rule: %v", err)
	}
	baselinePath := filepath.Join(root, retirement.ReleaseSurfaceFile)
	baseline, _ := os.ReadFile(baselinePath)
	if !strings.HasPrefix(string(baseline), "# Recorded at release v1.0.0.\n") {
		t.Fatalf("baseline header: %q", baseline)
	}
	writeSource(t, root, "kit/kit.go", "package kit\n\nfunc Keep() {}\n")
	err := run(root, "", false, ptr("v1.1.0"))
	if err == nil || !strings.Contains(err.Error(), "removal-on-stable-line") || !strings.Contains(err.Error(), "v1 is a stable line") {
		t.Fatalf("a ledgered removal on a stable line is refused: %v", err)
	}
	after, _ := os.ReadFile(baselinePath)
	if string(after) != string(baseline) {
		t.Fatal("a refused release must not replace the baseline")
	}
}

func TestReleaseOnAStableLineRefusesAChangedSignature(t *testing.T) {
	root := newRoot(t, "package kit\n\nfunc Keep(a int) {}\n")
	if err := run(root, "", false, ptr("v1.0.0")); err != nil {
		t.Fatal(err)
	}
	baselinePath := filepath.Join(root, retirement.ReleaseSurfaceFile)
	baseline, _ := os.ReadFile(baselinePath)
	writeSource(t, root, "kit/kit.go", "package kit\n\nfunc Keep(a, b int) {}\n")
	for name, call := range map[string]func() error{
		"plain":   func() error { return run(root, "", false, nil) },
		"release": func() error { return run(root, "", false, ptr("v1.1.0")) },
	} {
		err := call()
		if err == nil || !strings.Contains(err.Error(), "signature-change-on-stable-line") || !strings.Contains(err.Error(), "kit.Keep (func) changed signature since v1.0.0: was `(int)`, now `(int, int)`") {
			t.Fatalf("%s: a changed signature on a stable line is refused: %v", name, err)
		}
	}
	// The plain run wrote the changed record, so --check passes it as fresh and
	// still refuses the change.
	if err := run(root, "", true, nil); err == nil || !strings.Contains(err.Error(), "signature-change-on-stable-line") {
		t.Fatalf("--check refuses the change: %v", err)
	}
	if after, _ := os.ReadFile(baselinePath); string(after) != string(baseline) {
		t.Fatal("a refused release must not replace the baseline")
	}
}
