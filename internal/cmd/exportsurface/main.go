// Command exportsurface records the framework's exported API and checks it
// against the previous release. On a stable major line (v1 and later) no
// recorded identifier may be removed, change kind or change signature; otherwise
// every removed or changed-kind exported declaration must be in the
// retired-names ledger. The ledger may not lose a name recorded at that release.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/weiloon1234/Foundry-Go/internal/docsource"
	"github.com/weiloon1234/Foundry-Go/internal/retirement"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

func main() {
	flags := flag.NewFlagSet("exportsurface", flag.ContinueOnError)
	check := flags.Bool("check", false, "compare without writing")
	release := flags.String("release", "", "record the current inventory and ledger as the release `tag`")
	root := flags.String("root", ".", "framework source root")
	out := flags.String("out", "", "write the computed inventory here instead of the recorded file (for a checkout of an earlier tag)")
	if err := docsource.ParseFlags(flags, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, docsource.Diagnostics(err))
		os.Exit(1)
	}
	var tag *string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "release" {
			tag = release
		}
	})
	if err := run(*root, *out, *check, tag); err != nil {
		fmt.Fprintln(os.Stderr, docsource.Diagnostics(err))
		os.Exit(1)
	}
}

// run executes one command; tag is nil when --release was not given, so an empty
// tag is refused like any other bad tag.
func run(root, out string, check bool, tag *string) error {
	modes := 0
	for _, set := range []bool{check, out != "", tag != nil} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		return safeerror.New("--check, --out and --release are mutually exclusive; give at most one")
	}
	// A given tag is valid from here on, so an empty release means none.
	var release string
	if tag != nil {
		release = *tag
		if !retirement.ValidReleaseTag(release) {
			return safeerror.New("--release " + release + ": want a tag of the form vMAJOR.MINOR.PATCH, for example v0.53.0")
		}
		problem, err := retirement.ReleaseTagProblem(root, release)
		if err != nil {
			return err
		}
		if problem != "" {
			return safeerror.New("--release " + release + ": " + problem)
		}
	}
	current, err := retirement.Surface(root)
	if err != nil {
		return err
	}
	if out != "" {
		return os.WriteFile(out, current, 0o644)
	}
	if release != "" {
		// A removal the ledger does not name must be fixed before the baseline
		// that would hide it is replaced.
		if err := retirement.CheckRemovalsOf(root, current); err != nil {
			return err
		}
		ledger, err := retirement.LedgerNamesAt(root)
		if err != nil {
			return err
		}
		if err := write(root, retirement.SurfaceFile, current); err != nil {
			return err
		}
		if err := write(root, retirement.ReleaseSurfaceFile, retirement.ReleaseSurface(current, release)); err != nil {
			return err
		}
		return write(root, retirement.ReleaseLedgerFile, ledger)
	}
	recorded, err := os.ReadFile(filepath.Join(root, retirement.SurfaceFile))
	if check {
		if err != nil || !bytes.Equal(recorded, current) {
			return retirement.StaleSurface().Err()
		}
	} else if err := write(root, retirement.SurfaceFile, current); err != nil {
		return err
	}
	return retirement.CheckRemovals(root)
}

func write(root, name string, data []byte) error {
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
