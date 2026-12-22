package console

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

func TestScaffoldKindsMatchTheGenerator(t *testing.T) {
	var want []string
	for _, kind := range generate.ScaffoldKinds() {
		want = append(want, string(kind))
	}
	got := slices.Clone(scaffoldKinds)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("console scaffolds %v, the generator %v", got, want)
	}
}

// The tool's own flags are read from its source, because it is a main package.
func TestScaffoldFlagsMatchTheTool(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "cmd", "foundry", "scaffold.go"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, match := range regexp.MustCompile(`flags\.StringVar\([^,]+, "([a-z-]+)"`).FindAllStringSubmatch(string(source), -1) {
		want[match[1]] = true
	}
	got := map[string]bool{"dir": true, "name": true, "belongs-to": true, "has-many": true, "key": true}
	for _, kind := range scaffoldKinds {
		for _, option := range scaffoldOptions(kind) {
			got[option.name] = true
		}
	}
	if len(want) < 10 || !maps.Equal(got, want) {
		t.Fatalf("console flags %v, tool flags %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

func TestRelationArgumentsAreCheckedBeforeTheToolRuns(t *testing.T) {
	c, calls, _ := recordingConsole(t)
	for _, args := range [][]string{
		{"Post.Author", "--dir", ".", "--key", "AuthorID"},
		{"Post.Author", "--dir", ".", "--key", "AuthorID", "--belongs-to", "User", "--has-many", "User"},
		{"Post", "--dir", ".", "--key", "AuthorID", "--belongs-to", "User"},
		{"Post.Author", "--dir", ".", "--belongs-to", "User"},
		{"Post.Author", "--key", "AuthorID", "--belongs-to", "User"},
	} {
		if _, _, err := execute(t, c, append([]string{"make:relation"}, args...)...); cli.Status(err) != cli.InvalidUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("the tool ran for an invalid relation")
	}
}

func recordingConsole(t *testing.T) (*Console[testSettings], *[]string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := newTestConsole(t, root, testApplication())
	calls := &[]string{}
	c.child = func(_ context.Context, dir, executable string, args []string, streams cli.Streams) error {
		if dir != root || executable != "go" {
			t.Errorf("child %s in %s", executable, dir)
		}
		*calls = append(*calls, strings.Join(args, " "))
		_, err := io.WriteString(streams.Out, "tool output\n")
		return err
	}
	return c, calls, root
}

func TestToolCommandsRunThePinnedTool(t *testing.T) {
	c, calls, root := recordingConsole(t)
	generated := "tool foundry generate --recursive --dir ."
	for _, test := range []struct {
		args []string
		want []string
	}{
		{[]string{"generate"}, []string{generated}},
		{[]string{"generate:check"}, []string{generated + " --check"}},
		{[]string{"test", "--run", "X"}, []string{"test -run X -count 1 -timeout 5m0s ./..."}},
		{[]string{"test:race"}, []string{"test -race -run  -count 1 -timeout 5m0s ./..."}},
		{[]string{"make:model", "Widget", "--dir", ".", "--table", "widgets"}, []string{"tool foundry make model Widget --dir " + root + " --table widgets"}},
		{[]string{"make:job", "--name", "Send", "--dir", ".", "--id", "a.send"}, []string{"tool foundry make job Send --dir " + root + " --id a.send --queue default"}},
		{[]string{"make:migration", "Create", "--dir", ".", "--id", "i", "--origin", "app", "--version", "1"}, []string{"tool foundry make migration Create --dir " + root + " --id i --origin app --version 1"}},
		{[]string{"make:enum", "Color", "--dir", ".", "--cases", "red,blue"}, []string{"tool foundry make enum Color --dir " + root + " --cases red,blue"}},
		{[]string{"make:endpoint", "Note", "--dir", ".", "--id", "a.note", "--path", "/notes"}, []string{"tool foundry make endpoint Note --dir " + root + " --id a.note --method POST --path /notes"}},
		{[]string{"make:endpoint", "Note", "--dir", ".", "--id", "a.note", "--path", "/notes", "--access", "guarded", "--actor", "Member"}, []string{"tool foundry make endpoint Note --dir " + root + " --id a.note --method POST --path /notes --access guarded --actor Member"}},
		{[]string{"make:relation", "Post.Author", "--dir", ".", "--belongs-to", "User", "--key", "AuthorID"}, []string{"tool foundry make relation Post.Author --dir " + root + " --belongs-to User --key AuthorID"}},
		{[]string{"make:relation", "--name", "User.Posts", "--dir", ".", "--has-many", "Post", "--key", "AuthorID"}, []string{"tool foundry make relation User.Posts --dir " + root + " --has-many Post --key AuthorID"}},
		{[]string{"make:dto", "Meta", "--dir", "."}, []string{"tool foundry make dto Meta --dir " + root}},
		{[]string{"make:request", "Save", "--dir", "."}, []string{"tool foundry make dto Save --dir " + root + " --http body", generated}},
		{[]string{"make:response", "Saved", "--dir", "."}, []string{"tool foundry make dto Saved --dir " + root + " --role response --http response", generated}},
		{[]string{"make:dto", "Fault", "--dir", ".", "--http", "error"}, []string{"tool foundry make dto Fault --dir " + root + " --http error", generated}},
	} {
		*calls = nil
		out, diagnostics, err := execute(t, c, test.args...)
		if err != nil || out != "{\"ok\":true}\n" {
			t.Fatalf("%v = %q, %v", test.args, out, err)
		}
		if !slices.Equal(*calls, test.want) {
			t.Fatalf("%v ran %v, want %v", test.args, *calls, test.want)
		}
		if strings.Contains(test.args[0], "generate") && !strings.Contains(diagnostics, "tool output") {
			t.Fatalf("%v kept tool progress off stderr", test.args)
		}
	}
	*calls = nil
	if _, _, err := execute(t, c, "doctor", "--require-gopls"); err != nil || !slices.Equal(*calls, []string{"tool foundry doctor --dir . --format json --gopls gopls --require-gopls"}) {
		t.Fatal(*calls, err)
	}
}

func TestScaffoldTargetsStayInProject(t *testing.T) {
	c, calls, root := recordingConsole(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "../outside", "linked", "missing"} {
		if _, _, err := execute(t, c, "make:dto", "Example", "--dir", path); cli.Status(err) != cli.InvalidUsage {
			t.Fatal("unsafe scaffold target accepted", path, err)
		}
	}
	if len(*calls) != 0 {
		t.Fatal("the tool ran for an unsafe target")
	}
}
