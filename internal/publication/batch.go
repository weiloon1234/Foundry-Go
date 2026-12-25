package publication

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// scaffoldName also admits the dots and hyphens of a migration ID, which leads
// its file name; a leading letter or digit keeps the file visible to go build.
var scaffoldName = regexp.MustCompile(`^[\pL\pN][\pL\pN_.-]*_(migration|seeder|model|dto|job|command|endpoint|enum|middleware|rule|event|listener|policy|notification)\.go$`)

// Combine joins the plans of the directories below root into one plan.
func Combine(root string, writes []Write) (Plan, error) {
	plan := Plan{Changes: make(map[string][]byte), Before: make(map[string]File)}
	dirs := map[string]bool{".": true}
	for _, write := range writes {
		if write.Plan.distribution != nil {
			if len(writes) != 1 || write.Package.Dir != root || write.Plan.Scaffold || write.Plan.artifacts {
				return plan, fmt.Errorf("plugin distributions require one isolated publication root")
			}
			if err := write.Plan.distribution.Validate(); err != nil {
				return plan, err
			}
			for name := range write.Plan.Changes {
				if name != manifestName && !DistributionPath(name) {
					return plan, fmt.Errorf("invalid plugin distribution target")
				}
			}
			owner := *write.Plan.distribution
			plan.distribution = &owner
			plan.newDirs = slices.Clone(write.Plan.newDirs)
			for _, guard := range write.Plan.guards {
				dirs[guard] = true
			}
		}
		if write.Plan.artifacts {
			if len(writes) != 1 || write.Package.Dir != root || write.Plan.Scaffold {
				return plan, fmt.Errorf("client artifacts require one isolated publication directory")
			}
			for name := range write.Plan.Changes {
				if name != manifestName && !artifactName.MatchString(name) {
					return plan, fmt.Errorf("invalid client artifact target")
				}
			}
			plan.artifacts = true
		}
		if write.Plan.Scaffold {
			if len(writes) != 1 || len(write.Plan.Changes) != 1 || write.Package.Dir != root {
				return plan, fmt.Errorf("scaffolding must create exactly one file in one package")
			}
			plan.Scaffold = true
			for name, data := range write.Plan.Changes {
				if !scaffoldName.MatchString(name) || filepath.Base(name) != name || write.Plan.Before[name].Exists || data == nil {
					return plan, fmt.Errorf("invalid scaffold creation target")
				}
			}
		}
		relative, err := filepath.Rel(root, write.Package.Dir)
		relative = filepath.ToSlash(relative)
		if err != nil || !localPath(relative) {
			return plan, fmt.Errorf("package is outside generation root")
		}
		relative = filepath.ToSlash(relative)
		dirs[relative] = true
		for name, old := range write.Plan.Before {
			plan.Before[filepath.ToSlash(filepath.Join(relative, name))] = old
		}
		for name, data := range write.Plan.Changes {
			plan.Changes[filepath.ToSlash(filepath.Join(relative, name))] = data
		}
	}
	plan.guards = slices.Sorted(maps.Keys(dirs))
	return plan, nil
}

func localPath(path string) bool {
	return filepath.IsLocal(path) && !strings.Contains(path, "\\") && filepath.ToSlash(filepath.Clean(path)) == path
}

// AcquireGuards takes the process guard of each directory below root, or of root
// itself without dirs, and returns the function that releases them.
func AcquireGuards(root string, dirs []string) (func(), error) {
	if len(dirs) == 0 {
		dirs = []string{"."}
	}
	if err := validateGuardDirs(root, dirs); err != nil {
		return nil, err
	}
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	ordered := slices.Clone(dirs)
	slices.Sort(ordered)
	for _, dir := range ordered {
		unlock, err := acquireGuard(filepath.Join(root, dir))
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, unlock)
	}
	return release, nil
}

func validateGuardDirs(root string, dirs []string) error {
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, dir := range dirs {
		if !localPath(dir) || seen[dir] {
			return fmt.Errorf("invalid generation guard directory")
		}
		seen[dir] = true
		path := filepath.Join(canonical, dir)
		actual, err := filepath.EvalSymlinks(path)
		if err != nil || actual != path {
			return fmt.Errorf("generation package directories must exist without symlink traversal")
		}
		info, err := os.Stat(actual)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("generation guard path must be a directory")
		}
	}
	return nil
}

// SyncGuards flushes the guarded directories to disk.
func SyncGuards(root string, dirs []string) error {
	if len(dirs) == 0 {
		return syncDir(root)
	}
	for _, dir := range dirs {
		if err := syncDir(filepath.Join(root, dir)); err != nil {
			return err
		}
	}
	return nil
}

// RejectAncestor refuses dir while a publication of a directory above it is pending.
// A child package cannot independently publish over a pending graph journal.
// Recover at the recorded root so the whole selected graph is decided together.
func RejectAncestor(dir string) error {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	for parent := filepath.Dir(absolute); parent != absolute; parent = filepath.Dir(parent) {
		journalFile, err := ReadFile(filepath.Join(parent, LockName, journalName))
		if err != nil {
			return err
		}
		if journalFile.Exists {
			log, err := decodeJournal(journalFile.Data)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(parent, absolute)
			if err != nil {
				return err
			}
			if log.Version == 6 || slices.Contains(log.Guards, filepath.ToSlash(relative)) {
				return fmt.Errorf("package belongs to a pending graph publication; run foundry generate --recover --dir %s", parent)
			}
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	return nil
}

func stageName(prefix, name string) string {
	if filepath.Base(name) == name {
		return prefix + "-" + name
	}
	return prefix + "-path-" + hash([]byte(name))
}

// ReadWithin reads name below root; an absent file is no error.
// Use os.Root for graph targets so even a changed parent symlink cannot redirect
// reads, removals or renames outside the selected workspace directory tree.
func ReadWithin(root, name string) (File, error) {
	tree, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return File{}, nil
		}
		return File{}, err
	}
	defer tree.Close()
	info, err := tree.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return File{}, nil
	}
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, fmt.Errorf("refusing non-regular generation target %s", name)
	}
	file, err := tree.Open(name)
	if err != nil {
		return File{}, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, fmt.Errorf("refusing non-regular generation target %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxArtifactBytes+1))
	if err != nil {
		return File{}, err
	}
	if len(data) > MaxArtifactBytes {
		return File{}, fmt.Errorf("generation target exceeds %d MiB: %s", MaxArtifactBytes>>20, name)
	}
	return File{true, data, info.Mode().Perm()}, nil
}
func removeWithin(root, name string) error {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer tree.Close()
	return tree.Remove(name)
}

// ConfinedRename returns a rename that cannot leave root, and its close function.
func ConfinedRename(root string) (func(string, string) error, func() error, error) {
	tree, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, err
	}
	return func(from, to string) error {
		a, err := filepath.Rel(root, from)
		if err != nil {
			return err
		}
		b, err := filepath.Rel(root, to)
		if err != nil {
			return err
		}
		return tree.Rename(a, b)
	}, tree.Close, nil
}

// confinedCreate returns a publisher that hard-links a fully synced staged file,
// so it never replaces a target created concurrently. Staging cleanup removes
// only the other link, leaving the new file.
func confinedCreate(dir string) (func(string, string) error, func() error, error) {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	return func(from, to string) error {
		a, err := filepath.Rel(dir, from)
		if err != nil {
			return err
		}
		b, err := filepath.Rel(dir, to)
		if err != nil {
			return err
		}
		return tree.Link(a, b)
	}, tree.Close, nil
}
