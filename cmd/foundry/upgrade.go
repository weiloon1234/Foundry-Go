package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	semver "github.com/Masterminds/semver/v3"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/internal/changelog"
	"github.com/weiloon1234/Foundry-Go/internal/clidiag"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
	"github.com/weiloon1234/Foundry-Go/internal/doctor"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const upgradeUsage = `usage: foundry upgrade <version> [--from version] [--dir .] [--go go]
Move the application to a published framework release and bring everything that follows from the release up to date: go.mod, generated code, client contracts, guide links and rendered documents. The tool of the new release does the work after the requirement moved.
It stops at the first failure and names what is done and what is open; the same command goes on after the fix. It never commits, deploys or runs the application's own checks. At the end it lists what a person has to look at.
--from names the release that the application used before; without it the committed go.mod tells it.`

// upgradeWrites are the files of a module that an upgrade changes, as Git path patterns.
var upgradeWrites = []string{"go.mod", "go.sum", ":(glob)**/*_foundry.gen.*", ":(glob)**/.foundry-gen.json", ":(glob)**/AGENTS.md", ".claude/skills"}

// requiredFramework finds the framework's version in the text of a go.mod.
var requiredFramework = regexp.MustCompile(`(?m)^\s*(?:require\s+)?` + regexp.QuoteMeta(frameworkinfo.ModulePath) + `\s+(v\S+)`)

type upgrade struct {
	dir, goBinary, target, from string
	build                       frameworkinfo.Build
	stdout, stderr              io.Writer
	// replace continues in the tool of the new release. Tests observe it.
	replace func(path string, argv, environment []string) error
}

type upgradeStep struct {
	// name is the command that a person can run instead, or what the step does.
	name string
	run  func(context.Context) error
}

func runUpgrade(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if handled, err := subcommandHelp(args, stdout, upgradeUsage); handled {
		return err
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return clidiag.Usage(upgradeUsage)
	}
	u := upgrade{target: args[0], build: frameworkinfo.CurrentBuild(), stdout: stdout, stderr: stderr, replace: syscall.Exec}
	flags := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&u.from, "from", "", "release that the application used before (default: that of the committed go.mod)")
	flags.StringVar(&u.dir, "dir", ".", "application module directory")
	flags.StringVar(&u.goBinary, "go", "go", "installed Go executable")
	if err := cli.ParseFlags(flags, args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return clidiag.Usage("upgrade accepts one version")
	}
	return u.run(ctx)
}

func (u upgrade) run(ctx context.Context) error {
	root, err := documentationModule(u.dir)
	if err != nil {
		return err
	}
	u.dir = root
	selected, err := doctor.SelectedFramework(ctx, doctor.Options{Dir: root, Go: u.goBinary, Timeout: 30 * time.Second})
	if err != nil {
		return err
	}
	if selected.Selection.Main {
		return safeerror.New("upgrade works on an application; this is the framework module itself")
	}
	if selected.Replaced {
		return safeerror.New("go.mod replaces " + frameworkinfo.ModulePath + "; remove the replace directive before the upgrade")
	}
	current := selected.Selection.Version
	if u.target != current {
		return u.moveRequirement(ctx, current)
	}
	// A tool of another release would write its own output, not that of the selected one.
	if _, err := u.build.Check(selected.Selection); err != nil {
		return err
	}
	if u.from == "" {
		committed, err := u.output(ctx, "git", "show", "HEAD:./go.mod")
		match := requiredFramework.FindSubmatch(committed)
		if err != nil || match == nil {
			return safeerror.New("the committed go.mod does not name the release that the application used before; name it with --from")
		}
		u.from = string(match[1])
	}
	if _, err := semver.NewVersion(u.from); err != nil {
		return clidiag.Usage("--from takes a version such as v1.6.0")
	}
	if err := u.followRelease(ctx, selected); err != nil {
		return err
	}
	return u.report(ctx, selected)
}

// moveRequirement selects the target in go.mod and continues in the target's own tool.
func (u upgrade) moveRequirement(ctx context.Context, current string) error {
	target, err := u.moduleVersion(ctx, frameworkinfo.ModulePath+"@"+u.target)
	if err != nil {
		return safeerror.Wrap("the release "+u.target+" was not found; name a published version such as "+current, err)
	}
	next, err := semver.NewVersion(target)
	if err != nil {
		return safeerror.New("the release " + u.target + " has no usable version")
	}
	if present, err := semver.NewVersion(current); err == nil && next.LessThan(present) {
		return safeerror.New(fmt.Sprintf("%s is older than the selected %s; an upgrade does not go back", target, current))
	}
	if target != current {
		changed, err := u.changedFiles(ctx)
		if _, owned := safeerror.Text(err); owned {
			return err
		}
		if err != nil {
			return safeerror.New("the application is not in a readable Git work tree; the upgrade needs one, so that its changes can be reviewed")
		}
		if len(changed) != 0 {
			return safeerror.New("these files have uncommitted changes, and the upgrade writes them; commit them first:\n" + strings.TrimRight(string(changed), "\n"))
		}
		// The package path also brings the checksums that the new tool needs to start.
		get := []string{"get", frameworkinfo.ModulePath + "/cmd/foundry@" + target}
		fmt.Fprintln(u.stdout, "go "+strings.Join(get, " "))
		if err := u.command(ctx, u.goBinary, get...); err != nil {
			return safeerror.New("go.mod could not select " + target + "; see the message of go get")
		}
		// The new release can require a newer Go than the one that runs this tool.
		selected, err := u.moduleVersion(ctx, frameworkinfo.ModulePath)
		if err != nil {
			return safeerror.Wrap("the selected framework could not be read after go get; see the message of go list", err)
		}
		if selected != target {
			return safeerror.New(fmt.Sprintf("another requirement of go.mod selects %s instead of %s; upgrade that module first", selected, target))
		}
	}
	path, err := exec.LookPath(u.goBinary)
	if err != nil {
		return safeerror.New("Go was not found; install it or select an executable with --go")
	}
	argv := []string{u.goBinary, "-C", u.dir, "tool", "foundry", "upgrade", target, "--go", u.goBinary}
	if target != current && u.from == "" {
		u.from = current
	}
	if u.from != "" {
		argv = append(argv, "--from", u.from)
	}
	err = u.replace(path, argv, u.environment())
	return safeerror.Wrap("the tool of "+target+" could not be started; run `go tool foundry upgrade "+target+"`", err)
}

// moduleVersion resolves a module query, such as a path with @latest, to its version.
func (u upgrade) moduleVersion(ctx context.Context, query string) (string, error) {
	data, err := u.output(ctx, u.goBinary, "list", "-m", "-json", query)
	if err != nil {
		return "", err
	}
	var module struct{ Version string }
	err = json.Unmarshal(data, &module)
	return module.Version, err
}

// changedFiles lists the uncommitted changes in files that the upgrade writes.
func (u upgrade) changedFiles(ctx context.Context) ([]byte, error) {
	return u.output(ctx, "git", append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, upgradeWrites...)...)
}

// followRelease brings what depends on the release up to date. Every step can run again.
func (u upgrade) followRelease(ctx context.Context, selected doctor.Framework) error {
	command := func(name string, args ...string) upgradeStep {
		return upgradeStep{strings.Join(append([]string{name}, args...), " "), func(ctx context.Context) error {
			if name == "go" {
				name = u.goBinary
			}
			return u.command(ctx, name, args...)
		}}
	}
	steps := []upgradeStep{
		command("go", "mod", "tidy"),
		command("go", "tool", "foundry", "generate", "--recursive"),
		command("go", "tool", "foundry", "models", "check"),
		command("go", "tool", "foundry", "routes", "check"),
	}
	if u.has(contractsScript) {
		steps = append(steps, command("./"+contractsScript, "contracts:export"))
	}
	if u.has("client/package.json") {
		steps = append(steps, command("npm", "--prefix", "client", "run", "build"))
	}
	steps = append(steps,
		upgradeStep{"let the guide links of AGENTS.md and .claude/skills name " + guideName(selected), func(ctx context.Context) error {
			names, err := activeDocuments(ctx, u.dir)
			if err != nil {
				return err
			}
			return renderGuideLinks(u.dir, names, selected)
		}},
		command("go", "tool", "foundry", "docs", "render"),
		command("go", "tool", "foundry", "docs", "check"),
	)
	for i, step := range steps {
		if _, err := fmt.Fprintf(u.stdout, "[%d/%d] %s\n", i+1, len(steps), step.name); err != nil {
			return err
		}
		if err := step.run(ctx); err != nil {
			// A command has printed its own message.
			if text, owned := safeerror.Text(err); owned {
				fmt.Fprintln(u.stderr, text)
			}
			message := fmt.Sprintf("the upgrade to %s stopped at: %s", u.target, step.name)
			for _, part := range []struct {
				title string
				steps []upgradeStep
			}{{"Done", steps[:i]}, {"Open", steps[i+1:]}} {
				for _, other := range part.steps {
					message += "\n" + part.title + ": " + other.name
				}
			}
			message += fmt.Sprintf("\nCorrect the cause, then run `go tool foundry upgrade %s --from %s` again. Nothing is committed.", u.target, u.from)
			return safeerror.Owned(message, err)
		}
	}
	return nil
}

// contractsScript exports the client contracts in an application made from the starter.
const contractsScript = "scripts/client-contracts.sh"

func (u upgrade) has(name string) bool {
	info, err := os.Stat(filepath.Join(u.dir, name))
	return err == nil && info.Mode().IsRegular()
}

// report lists what no step can decide.
func (u upgrade) report(ctx context.Context, selected doctor.Framework) error {
	var out strings.Builder
	fmt.Fprintf(&out, "\nThe application follows %s. Nothing is committed.\n", u.target)
	if !u.has(contractsScript) {
		out.WriteString("\nOpen: this application has no " + contractsScript + ". When it has a generated client, export its contracts and build it.\n")
	}
	if u.from == u.target {
		out.WriteString("\nThe committed go.mod names this release already. Run the command again with --from and the release before it, to see what needs a look.\n")
		_, err := io.WriteString(u.stdout, out.String())
		return err
	}
	data, err := markdown.ReadFile(selected.Dir, changelog.File, markdown.DocumentLimit(changelog.File))
	if err != nil {
		return err
	}
	releases, err := changelog.Between(changelog.Read(data), u.from, u.target)
	if err != nil {
		return err
	}
	fmt.Fprintf(&out, "\nWhat needs a look after %s (paths are those of %s):\n", u.from, selected.Dir)
	for _, release := range releases {
		fmt.Fprintf(&out, "\n%s\n", release.Version)
		for _, item := range release.Look {
			out.WriteString("- " + item + "\n")
		}
		if !release.Listed {
			fmt.Fprintf(&out, "- This section has no list; read lines %d to %d of %s.\n", release.First, release.Last, changelog.File)
		} else if len(release.Look) == 0 {
			out.WriteString("- Nothing.\n")
		}
	}
	out.WriteString("\n" + u.deployTools(ctx, selected) + "\n")
	out.WriteString("\nThen review the changes with `git diff` and run the application's whole check.\n")
	_, err = io.WriteString(u.stdout, out.String())
	return err
}

// deployTools tells whether the servers need the tools of the new release.
func (u upgrade) deployTools(ctx context.Context, selected doctor.Framework) string {
	const advice = " Run ACTION=tools-plan for each server before its next deploy, and ACTION=tools-apply when the plan shows an upgrade."
	var before struct{ Dir string }
	data, err := u.output(ctx, u.goBinary, "mod", "download", "-json", frameworkinfo.ModulePath+"@"+u.from)
	if err != nil || json.Unmarshal(data, &before) != nil || before.Dir == "" {
		return "The deploy tools of " + u.from + " could not be read for a comparison." + advice
	}
	old, oldErr := deployFiles(before.Dir)
	current, err := deployFiles(selected.Dir)
	if oldErr != nil || err != nil {
		return "The deploy tools of the two releases could not be compared." + advice
	}
	if maps.EqualFunc(old, current, bytes.Equal) {
		return "The deploy tools are the same."
	}
	return "The deploy tools changed." + advice
}

// deployFiles reads the deploy tools of a framework module, without their tests.
func deployFiles(module string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	tools := os.DirFS(filepath.Join(module, filepath.Dir(frameworkinfo.DeployEntry), ".."))
	err := fs.WalkDir(tools, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == "tests" {
				return fs.SkipDir
			}
			return nil
		}
		files[name], err = fs.ReadFile(tools, name)
		return err
	})
	return files, err
}

// command runs a step in the application, with its output on the terminal.
func (u upgrade) command(ctx context.Context, name string, args ...string) error {
	return u.start(ctx, u.stdout, name, args)
}

func (u upgrade) output(ctx context.Context, name string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := u.start(ctx, &out, name, args)
	return out.Bytes(), err
}

func (u upgrade) start(ctx context.Context, stdout io.Writer, name string, args []string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = u.dir, u.environment()
	cmd.Stdout, cmd.Stderr = stdout, u.stderr
	// An interrupted generator still recovers its publication.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	if errors.Is(err, exec.ErrNotFound) {
		return safeerror.Owned(name+" was not found; install it", err)
	}
	// A command that did not start has printed nothing.
	var reason syscall.Errno
	if cmd.Process == nil && errors.As(err, &reason) {
		return safeerror.Owned(name+" could not be started: "+reason.Error(), err)
	}
	return err
}

// environment keeps a workspace file out of the upgrade: only go.mod selects a release.
// A process that replaces this one reads the first of two entries, so one remains.
func (u upgrade) environment() []string {
	others := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GOWORK=") })
	return append(others, "GOWORK=off")
}
