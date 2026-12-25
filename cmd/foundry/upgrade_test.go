package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/doctor"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

// upgradeFixture is an application whose committed go.mod selects v1.5.0. Its go
// binary reads the selected version from go.mod, moves it for `go get`, records
// each step in the file "calls" and refuses the step that the file "refuse"
// names. The release of `go get` needs a newer Go. Its git reports the file "changed".
func upgradeFixture(t *testing.T) (app string, u upgrade) {
	t.Helper()
	app, modules := t.TempDir(), t.TempDir()
	app, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	putDocumentation(t, app, "go.mod", "module example.test/app\n\nrequire (\n\t"+frameworkinfo.ModulePath+" v1.5.0\n)\n")
	putDocumentation(t, app, "AGENTS.md", "[Guides](https://"+frameworkinfo.ModulePath+"/tree/v1.5.0/docs/guides).\n")
	for _, version := range []string{"v1.5.0", "v1.6.0", "v1.7.0"} {
		putDocumentation(t, modules, version+"/tools/deploy/local/cli.py", "same\n")
		putDocumentation(t, modules, version+"/tools/deploy/tests/test_cli.py", version+"\n")
	}
	putDocumentation(t, modules, "v1.7.0/tools/deploy/lib/units.py", "new\n")
	putDocumentation(t, modules, "v1.7.0/CHANGELOG.md", "# Changelog\n\n## v1.7.0 — 2027-01-02\n\nWhat needs a look before the upgrade:\n\n- **Upgrade step.** Look here.\n\n## v1.6.0 — 2026-12-24\n\nText.\n\n## v1.5.0 — 2026-12-23\n\nOld text.\n")
	putDocumentation(t, modules, "v1.6.0/CHANGELOG.md", "# Changelog\n\n## v1.6.0 — 2026-12-24\n\nText.\n")
	git := t.TempDir()
	putDocumentation(t, git, "behaviour", `case "$1" in
show) test "$2" = HEAD:./go.mod && echo 'require github.com/weiloon1234/Foundry-Go v1.5.0' ;;
status) cat "$FOUNDRY_TEST_UPGRADE_STATE/changed" ;;
*) exit 1 ;;
esac
`)
	if err := os.Symlink(fakeGoScript, filepath.Join(git, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", git+string(os.PathListSeparator)+os.Getenv("PATH"))
	state := t.TempDir()
	putDocumentation(t, state, "changed", "")
	t.Setenv("FOUNDRY_TEST_UPGRADE_STATE", state)
	t.Setenv("FOUNDRY_TEST_UPGRADE_MODULES", modules)
	goBinary := fakeGo(t, `test "$GOWORK" = off || exit 90
module=github.com/weiloon1234/Foundry-Go
selected=$(sed -n "s|.*$module ||p" go.mod)
case "$*" in
"list -m -json $module") if test "$GOTOOLCHAIN" = local && test -e "$FOUNDRY_TEST_UPGRADE_STATE/newer"; then exit 1; fi
  printf '{"Path":"%s","Version":"%s","Dir":"%s"}\n' "$module" "$selected" "$FOUNDRY_TEST_UPGRADE_MODULES/$selected"; exit 0 ;;
"list -m -json $module@latest") printf '{"Version":"v1.7.0"}\n'; exit 0 ;;
"list -m -json $module@v9"*) exit 1 ;;
"list -m -json $module@"*) printf '{"Version":"%s"}\n' "${4#*@}"; exit 0 ;;
"mod download -json $module@"*) printf '{"Dir":"%s"}\n' "$FOUNDRY_TEST_UPGRADE_MODULES/${4#*@}"; exit 0 ;;
esac
echo "$*" >>"$FOUNDRY_TEST_UPGRADE_STATE/calls"
if test "$*" = "$(cat "$FOUNDRY_TEST_UPGRADE_STATE/refuse" 2>/dev/null)"; then echo "the step's own message" >&2; exit 1; fi
if test "$1" = get; then sed "s|$module .*|$module ${2#*@}|" go.mod >"$FOUNDRY_TEST_UPGRADE_STATE/go.mod" && cp "$FOUNDRY_TEST_UPGRADE_STATE/go.mod" go.mod && touch "$FOUNDRY_TEST_UPGRADE_STATE/newer"; fi
`)
	return app, upgrade{dir: app, goBinary: goBinary, stdout: io.Discard, stderr: io.Discard, replace: func(string, []string, []string) error {
		t.Error("the upgrade started another tool")
		return nil
	}}
}

func upgradeCalls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("FOUNDRY_TEST_UPGRADE_STATE"), "calls"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestUpgradeMovesTheRequirementAndContinuesInTheNewTool(t *testing.T) {
	app, u := upgradeFixture(t)
	u.target, u.build = "latest", frameworkinfo.Build{Version: "v1.5.0"}
	t.Setenv("GOWORK", filepath.Join(app, "go.work"))
	var argv, workspace []string
	u.replace = func(_ string, arguments, environment []string) error {
		argv = arguments
		for _, entry := range environment {
			if strings.HasPrefix(entry, "GOWORK=") {
				workspace = append(workspace, entry)
			}
		}
		return nil
	}
	if err := u.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{u.goBinary, "-C", app, "tool", "foundry", "upgrade", "v1.7.0", "--go", u.goBinary, "--from", "v1.5.0"}; !slices.Equal(argv, want) {
		t.Errorf("continued with %q, want %q", argv, want)
	}
	// The new process reads the first entry, so a second one does not correct it.
	if !slices.Equal(workspace, []string{"GOWORK=off"}) {
		t.Errorf("a workspace file could select another release: %q", workspace)
	}
	if got, want := upgradeCalls(t), []string{"get " + frameworkinfo.ModulePath + "/cmd/foundry@v1.7.0"}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestUpgradeRefusesBeforeItChangesAnything(t *testing.T) {
	for name, test := range map[string]struct {
		target, want string
		changed      string
	}{
		"older":        {target: "v1.4.0", want: "v1.4.0 is older than the selected v1.5.0"},
		"not found":    {target: "v9.0.0", want: "the release v9.0.0 was not found"},
		"uncommitted":  {target: "v1.7.0", want: "these files have uncommitted changes, and the upgrade writes them; commit them first:\n M AGENTS.md", changed: " M AGENTS.md\n"},
		"no work tree": {target: "v1.7.0", want: "not in a readable Git work tree", changed: "-"},
	} {
		t.Run(name, func(t *testing.T) {
			_, u := upgradeFixture(t)
			u.target = test.target
			state := os.Getenv("FOUNDRY_TEST_UPGRADE_STATE")
			putDocumentation(t, state, "changed", test.changed)
			if test.changed == "-" {
				if err := os.Remove(filepath.Join(state, "changed")); err != nil {
					t.Fatal(err)
				}
			}
			if err := u.run(t.Context()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error %v, want %q", err, test.want)
			}
			if calls := upgradeCalls(t); calls[0] != "" {
				t.Errorf("changed the application: %q", calls)
			}
		})
	}
}

// Uncommitted work in a file that the upgrade does not write does not stop it.
func TestUpgradeLooksOnlyAtTheFilesThatItWrites(t *testing.T) {
	app := t.TempDir()
	written := []string{".claude/skills/orm/SKILL.md", "AGENTS.md", "client/generated/.foundry-gen.json", "client/generated/contracts_foundry.gen.ts", "go.mod", "go.sum", "internal/orders/order_foundry.gen.go", "web/AGENTS.md"}
	for _, name := range append([]string{"README.md", ".claude/settings.json", "internal/orders/order.go"}, written...) {
		putDocumentation(t, app, name, "text\n")
	}
	if output, err := exec.Command("git", "init", "-q", app).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	changed, err := upgrade{dir: app, stderr: io.Discard}.changedFiles(t.Context())
	if want := "?? " + strings.Join(written, "\n?? ") + "\n"; err != nil || string(changed) != want {
		t.Fatalf("%v\n%s\nwant\n%s", err, changed, want)
	}
}

func TestUpgradeStopsAtTheFirstFailureAndGoesOn(t *testing.T) {
	app, u := upgradeFixture(t)
	putDocumentation(t, app, "go.mod", "module example.test/app\n\nrequire (\n\t"+frameworkinfo.ModulePath+" v1.7.0\n)\n")
	u.target, u.build = "v1.7.0", frameworkinfo.Build{Version: "v1.7.0"}
	var stdout, stderr strings.Builder
	u.stdout, u.stderr = &stdout, &stderr
	refuse := filepath.Join(os.Getenv("FOUNDRY_TEST_UPGRADE_STATE"), "refuse")
	if err := os.WriteFile(refuse, []byte("tool foundry models check"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := u.run(t.Context())
	want := `the upgrade to v1.7.0 stopped at: go tool foundry models check
Done: go mod tidy
Done: go tool foundry generate --recursive
Open: go tool foundry routes check
Open: let the guide links of AGENTS.md and .claude/skills name v1.7.0
Open: go tool foundry docs render
Open: go tool foundry docs check
Correct the cause, then run ` + "`go tool foundry upgrade v1.7.0 --from v1.5.0`" + ` again. Nothing is committed.`
	if err == nil || err.Error() != want || stderr.String() != "the step's own message\n" || strings.Contains(stdout.String(), "What needs a look") {
		t.Fatalf("%v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	if err := os.Remove(refuse); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if err := u.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(filepath.Join(app, "AGENTS.md")); err != nil || string(text) != "[Guides](https://"+frameworkinfo.ModulePath+"/tree/v1.7.0/docs/guides).\n" {
		t.Error("guide link", string(text), err)
	}
	for _, want := range []string{
		"[7/7] go tool foundry docs check\n", "The application follows v1.7.0. Nothing is committed.\n", "What needs a look after v1.5.0 (paths are those of ",
		"Open: this application has no scripts/client-contracts.sh.",
		"\nv1.7.0\n- **Upgrade step.** Look here.\n\nv1.6.0\n- This section has no list; read lines 9 to 11 of CHANGELOG.md.\n\nThe deploy tools changed. Run ACTION=tools-plan",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("no %q in\n%s", want, stdout.String())
		}
	}
}

// The deploy tools of an instance do not change with their tests.
func TestUpgradeTellsUnchangedDeployTools(t *testing.T) {
	app, u := upgradeFixture(t)
	putDocumentation(t, app, "go.mod", "module example.test/app\n\nrequire "+frameworkinfo.ModulePath+" v1.6.0\n")
	putDocumentation(t, app, "scripts/client-contracts.sh", "#!/bin/sh\necho \"contracts $1\"\n")
	if err := os.Chmod(filepath.Join(app, "scripts/client-contracts.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	u.target, u.stdout = "v1.6.0", &stdout
	if err := u.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\ncontracts contracts:export\n", "The deploy tools are the same.\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("no %q in\n%s", want, stdout.String())
		}
	}
	if strings.Contains(stdout.String(), "Open:") {
		t.Error("an exported contract is reported as open")
	}
}

// A script without its execute bit prints nothing itself.
func TestUpgradeTellsWhyAStepDidNotStart(t *testing.T) {
	app, u := upgradeFixture(t)
	putDocumentation(t, app, "go.mod", "module example.test/app\n\nrequire "+frameworkinfo.ModulePath+" v1.6.0\n")
	putDocumentation(t, app, "scripts/client-contracts.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(app, "scripts/client-contracts.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	u.target, u.stderr = "v1.6.0", &stderr
	err := u.run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "stopped at: ./scripts/client-contracts.sh contracts:export") || stderr.String() != "./scripts/client-contracts.sh could not be started: permission denied\n" {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
}

func TestUpgradeNamesAMissingGit(t *testing.T) {
	_, u := upgradeFixture(t)
	tools := t.TempDir()
	for _, name := range []string{"sh", "sed", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools)
	u.target = "v1.7.0"
	if err := u.run(t.Context()); err == nil || err.Error() != "git was not found; install it" {
		t.Fatal(err)
	}
}

// The committed go.mod of this application names the target, so nothing tells
// which release it used before.
func TestUpgradeAsksForTheReleaseBefore(t *testing.T) {
	_, u := upgradeFixture(t)
	var stdout strings.Builder
	u.target, u.stdout = "v1.5.0", &stdout
	if err := u.run(t.Context()); err != nil || !strings.Contains(stdout.String(), "Run the command again with --from") || strings.Contains(stdout.String(), "What needs a look") {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
}

func TestUpgradeUsage(t *testing.T) {
	for _, args := range [][]string{{"upgrade"}, {"upgrade", "--dir", "."}, {"upgrade", "v1.7.0", "v1.8.0"}} {
		if err := run(t.Context(), args, io.Discard, io.Discard); cli.Status(err) != cli.InvalidUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	app, u := upgradeFixture(t)
	u.dir, u.target, u.from = app, "v1.5.0", "main"
	if err := u.run(t.Context()); cli.Status(err) != cli.InvalidUsage {
		t.Error(err)
	}
}

func TestGuideLinksNameTheSelectedRelease(t *testing.T) {
	const base = "https://" + frameworkinfo.ModulePath
	commit := "0be8edd5c1a2b3c4d5e6f708192a3b4c5d6e7f80"
	tag := doctor.Framework{Selection: frameworkinfo.Selection{Version: "v1.7.0"}, Revision: commit}
	unknown := doctor.Framework{Selection: tag.Selection}
	pseudo := doctor.Framework{Selection: frameworkinfo.Selection{Version: "v1.7.1-0.20270103000000-0123456789ab"}}
	for _, test := range []struct {
		framework doctor.Framework
		name      string
		valid     bool
	}{
		{tag, "v1.7.0", true}, {tag, commit, true}, {tag, commit[:7], true}, {tag, "main", true}, {tag, "v1.6.0", false}, {tag, "0123456789ab", false},
		{pseudo, "0123456789ab", true}, {pseudo, "0123456789abcdef", true}, {pseudo, "v1.7.0", false}, {pseudo, commit, false},
		{unknown, commit, true}, {unknown, "v1.6.0", false},
	} {
		err := checkGuideLinks("AGENTS.md", []byte("Text.\n\n[Guides]("+base+"/tree/"+test.name+"/docs/guides)\n"), test.framework)
		if (err == nil) != test.valid {
			t.Errorf("%s with %s: %v", test.name, test.framework.Selection.Version, err)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "AGENTS.md:3: [guide-release] guide link: names "+test.name+", this module selects "+test.framework.Selection.Version+"; write ") {
			t.Error(err)
		}
	}
	for _, text := range []string{base + "/tree/v1.0.0/internal", base + "/issues/1", "https://github.com/other/Foundry-Go/tree/v1.0.0/docs/guides"} {
		if err := checkGuideLinks("AGENTS.md", []byte(text), tag); err != nil {
			t.Error(err)
		}
	}
	root := t.TempDir()
	putDocumentation(t, root, "AGENTS.md", base+"/tree/v1.0.0/docs/guides and "+base+"/blob/v1.6.0/docs/guides/orm.md#recipe, "+base+"/tree/main/docs, "+base+"/tree/"+commit+"/docs\n")
	if err := renderGuideLinks(root, []string{"AGENTS.md"}, tag); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if want := base + "/tree/v1.7.0/docs/guides and " + base + "/blob/v1.7.0/docs/guides/orm.md#recipe, " + base + "/tree/main/docs, " + base + "/tree/" + commit + "/docs\n"; err != nil || string(got) != want {
		t.Errorf("%s, want %s (%v)", got, want, err)
	}
}

func TestDocsCheckRefusesLinksToTheGuidesOfAnotherRelease(t *testing.T) {
	app, _, goBinary, build := documentationFixture(t, "match")
	putDocumentation(t, app, "AGENTS.md", "[Guides](https://"+frameworkinfo.ModulePath+"/tree/v0.10.0/docs/guides)\n")
	err := checkDocs(t.Context(), app, goBinary, build)
	if err == nil || !strings.Contains(err.Error(), "AGENTS.md:1: [guide-release] guide link: names v0.10.0, this module selects v0.11.0; write v0.11.0 in the link") {
		t.Fatal(err)
	}
	putDocumentation(t, app, "AGENTS.md", "[Guides](https://"+frameworkinfo.ModulePath+"/tree/v0.11.0/docs/guides)\n")
	if err := checkDocs(t.Context(), app, goBinary, build); err != nil {
		t.Fatal(err)
	}
}
