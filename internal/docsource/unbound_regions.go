package docsource

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
)

// The scan is bounded. It visits at most maxScannedSources source files, the
// kinds a binding may name (never entering an excluded directory, a nested
// module or a symbolic link), and reads at most markdown.MaxSourceBytes of each.
// A file is parsed only when those bytes contain regionProbe. Parsed files and
// the files documents already bound share the run's markdown.MaxRunBytes.
const (
	maxScannedSources = markdown.MaxDocuments
	regionProbe       = "doc-example:"
)

// checkUnboundRegions reports every region no document binds. A source file
// without regionProbe costs one bounded read and nothing else: it is never
// parsed, so an oversized, @ts-nocheck or otherwise unparsable file that holds no
// marker cannot fail the check. A file with a marker keeps the diagnosis a
// binding of it would get.
func checkUnboundRegions(policy Policy, root string, documents []Document, sources map[string]source, total int) error {
	type binding struct{ source, region string }
	bound := make(map[binding]bool)
	for _, document := range documents {
		for _, inclusion := range document.Inclusions {
			bound[binding{inclusion.Source, inclusion.Region}] = true
		}
	}
	var findings []diagnostic.Diagnostic
	scanned := 0
	roots := append(slices.Clone(applicationGoRoots), applicationTypeScriptRoots...)
	for _, prefix := range roots {
		base := filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(prefix, "/")))
		if _, err := os.Lstat(base); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(base, func(filename string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if entry.IsDir() {
				if _, excluded := applicationExclusion(entry.Name()); excluded {
					return filepath.SkipDir
				}
				if _, err := os.Lstat(filepath.Join(filename, "go.mod")); err == nil {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			relative, err := filepath.Rel(root, filename)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(relative)
			language, err := policy.approve(root, testingSkill+"SKILL.md", name)
			if err != nil {
				return nil
			}
			scanned++
			if scanned > maxScannedSources {
				return finding(policy, diagnostic.DocLimit, name, 0).Say("source scan", fmt.Sprintf("more than %d bindable source files", maxScannedSources)).To("move code that is not part of this application into a nested module (a directory with its own go.mod)").Err()
			}
			value, cached := sources[name]
			if !cached {
				data, whole, err := markdown.ReadPrefix(root, name, markdown.MaxSourceBytes)
				if err != nil {
					return err
				}
				if !bytes.Contains(data, []byte(regionProbe)) {
					return nil
				}
				if whole {
					value, err = sourceFromData(policy, name, language, data)
				} else {
					// Only a marked file this large reaches here; reading it again gives the binding's own refusal.
					value, err = loadSource(policy, root, name, language)
				}
				if err != nil {
					return err
				}
				total += value.bytes
				if total > markdown.MaxRunBytes {
					return finding(policy, diagnostic.DocLimit, name, 0).Say("inputs", fmt.Sprintf("over %d bytes per run", markdown.MaxRunBytes)).To("split the teaching corpus").Err()
				}
			}
			regions := make([]string, 0, len(value.regions))
			for region := range value.regions {
				regions = append(regions, region)
			}
			slices.Sort(regions)
			for _, region := range regions {
				if !bound[binding{name, region}] {
					findings = append(findings, finding(policy, diagnostic.DocExampleUnbound, name, value.regions[region].first-1).
						Say(region, "source region has no document binding").
						To("bind it from a document with `<!-- compiled-source: "+name+"#"+region+" -->` above a fenced block, or remove the two marker lines"))
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return diagnostic.Join(findings)
}
