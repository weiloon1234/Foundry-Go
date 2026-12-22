package devserver

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type fileStamp struct {
	modTime time.Time
	size    int64
}

type watcher struct {
	root  string
	extra []string
}

func newWatcher(root string, extra []string) *watcher {
	return &watcher{
		root:  root,
		extra: slices.Clone(extra),
	}
}

func (w *watcher) snapshot() map[string]fileStamp {
	stamps := make(map[string]fileStamp)

	addRegular := func(path string) {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			stamps[path] = fileStamp{modTime: info.ModTime(), size: info.Size()}
		}
	}

	walkDirectory := func(rootPath string, fileFilter func(name string) bool) {
		_ = filepath.WalkDir(rootPath, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				// The walk root was asked for by path, so its name never skips it.
				if path != rootPath && ignoredDirectory(entry.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() && (fileFilter == nil || fileFilter(entry.Name())) {
				if info, err := entry.Info(); err == nil {
					stamps[path] = fileStamp{modTime: info.ModTime(), size: info.Size()}
				}
			}
			return nil
		})
	}

	// 1. Default Go module conventions: cmd/ and internal/ packages.
	for _, dir := range []string{"cmd", "internal"} {
		walkDirectory(filepath.Join(w.root, dir), isGoSource)
	}

	// 2. Module root Go sources (excluding tests).
	if entries, err := os.ReadDir(w.root); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && isGoSource(entry.Name()) {
				addRegular(filepath.Join(w.root, entry.Name()))
			}
		}
	}

	// 3. Module build definitions.
	addRegular(filepath.Join(w.root, "go.mod"))
	addRegular(filepath.Join(w.root, "go.sum"))

	// 4. App-specified extra inputs (globs, directories, single files).
	addExtraPath := func(pattern string) {
		if pattern == "" {
			return
		}
		target := pattern
		if !filepath.IsAbs(target) {
			target = filepath.Join(w.root, target)
		}

		// If the path literally exists on disk, add it directly (file or directory).
		// This avoids treating bracketed directory paths (e.g. /tmp/app[1]/local.env) as glob patterns.
		if info, err := os.Stat(target); err == nil {
			if info.Mode().IsRegular() {
				stamps[target] = fileStamp{modTime: info.ModTime(), size: info.Size()}
				return
			}
			if info.IsDir() {
				// WalkDir does not descend into a root that is a symlink.
				if link, err := os.Lstat(target); err == nil && link.Mode()&fs.ModeSymlink != 0 {
					if resolved, err := filepath.EvalSymlinks(target); err == nil {
						target = resolved
					}
				}
				walkDirectory(target, nil)
				return
			}
		}

		// Otherwise, if pattern contains glob characters, evaluate matches.
		if strings.ContainsAny(pattern, "*?[") {
			rel := pattern
			if filepath.IsAbs(pattern) {
				if r, err := filepath.Rel(w.root, pattern); err == nil && !strings.HasPrefix(r, "..") {
					rel = r
				}
			}
			// fs.Glob starts below the leading elements without metacharacters:
			// it matches nothing through "." or ".." elements, and the path of the
			// root may itself hold metacharacters. A Windows volume name is literal.
			base, rest := filepath.Clean(rel), ""
			for strings.ContainsAny(base[len(filepath.VolumeName(base)):], "*?[") {
				dir, name := filepath.Split(base)
				base, rest = filepath.Clean(dir), path.Join(name, rest)
			}
			if !filepath.IsAbs(base) {
				base = filepath.Join(w.root, base)
			}
			if matches, err := fs.Glob(os.DirFS(base), rest); err == nil {
				for _, match := range matches {
					matchedPath := filepath.Join(base, filepath.FromSlash(match))
					if info, err := os.Stat(matchedPath); err == nil {
						if info.Mode().IsRegular() {
							stamps[matchedPath] = fileStamp{modTime: info.ModTime(), size: info.Size()}
						} else if info.IsDir() && !ignoredDirectory(info.Name()) {
							walkDirectory(matchedPath, nil)
						}
					}
				}
			}
		}
	}

	for _, pattern := range w.extra {
		addExtraPath(pattern)
	}

	return stamps
}

// ignoredDirectory reports a directory that is not watched unless named literally.
func ignoredDirectory(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "vendor"
}

func isGoSource(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
}
