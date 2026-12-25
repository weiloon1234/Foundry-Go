package foundry_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/frameworkinfo"
)

// An application compiles and links every package that its imports reach. The
// generator and the source checks need the go/ packages of the standard library,
// which bring debug/elf and more; no package of an application may reach those.
func TestApplicationPackagesDoNotReachSourceAnalysis(t *testing.T) {
	// The v1 signatures of these two name result types of internal/generate.
	exempt := map[string]bool{"plugin/assets": true, "plugin/scaffold": true}
	imports := packageImports(t)
	from := make(map[string]string)
	var queue []string
	for name := range imports {
		root, _, _ := strings.Cut(name, "/")
		if !exempt[name] && !slices.Contains([]string{"internal", "testkit", "tests", "tools", "cmd"}, root) {
			from[name] = ""
			queue = append(queue, name)
		}
	}
	for ; len(queue) != 0; queue = queue[1:] {
		for _, imported := range imports[queue[0]] {
			if strings.HasPrefix(imported, "go/") && imported != "go/token" {
				chain := imported
				for name := queue[0]; name != ""; name = from[name] {
					chain = name + " -> " + chain
				}
				t.Errorf("applications would link Go source analysis: %s", chain)
				break
			}
			name, own := strings.CutPrefix(imported, frameworkinfo.ModulePath+"/")
			if _, seen := from[name]; own && !seen {
				from[name] = queue[0]
				queue = append(queue, name)
			}
		}
	}
}

// packageImports maps each package directory of the module to the imports of
// its non-test files for every platform.
func packageImports(t *testing.T) map[string][]string {
	t.Helper()
	result := make(map[string][]string)
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == "." {
				return nil
			}
			if name := entry.Name(); strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(path))
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			result[dir] = append(result[dir], imported)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
