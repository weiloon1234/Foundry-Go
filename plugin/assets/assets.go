// Package assets distributes immutable plugin files through Foundry's shared
// guarded publisher. Publication is explicit and never part of application boot.
package assets

import (
	"context"
	"fmt"
	"sort"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/generate"
	"github.com/weiloon1234/Foundry-Go/internal/publication"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/plugin/manifest"
)

// ID identifies an asset bundle within a plugin.
type ID string

// File contains an asset path and its bytes.
type File struct {
	// Path is slash-separated and relative to the publication root, at most 512 bytes and 16 components, and unique
	// ignoring case. A component uses ASCII letters, digits, "_", "." or "-", starts with a letter, digit or "_",
	// does not end with "." and is not a Windows device name such as "con".
	Path string
	// Data is the file's content, at most MaxFileBytes bytes; nil publishes an empty file.
	Data []byte
}

// FileInfo describes an asset path and byte count.
type FileInfo struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

// Report is the generator's publication report.
type Report = generate.Report

// Recovery is the generator's distribution recovery information.
type Recovery = generate.Recovery

// MaxFiles is the most files one bundle or scaffold render may hold; a larger set is refused.
const MaxFiles = publication.MaxDistributionFiles

// MaxBytes is the most bytes all files of one bundle or scaffold render may hold together, 32 MiB.
const MaxBytes = publication.MaxDistributionBytes

// MaxFileBytes is the most bytes one distributed file may hold, 8 MiB.
const MaxFileBytes = publication.MaxDistributionFileBytes

// Bundle snapshots every source file. It is safe to share across applications;
// inspection returns copies and publication does not modify the bundle.
type Bundle struct {
	info  manifest.Distribution
	files map[string][]byte
}

// New validates the plugin distribution and snapshots files into an asset bundle.
func New(declaration manifest.Manifest, id ID, files ...File) (*Bundle, error) {
	if err := declaration.Validate(); err != nil {
		return nil, err
	}
	info := manifest.Distribution{Plugin: declaration.ID, Release: declaration.Version, Kind: manifest.Assets, Name: string(id)}
	if err := info.Validate(); err != nil {
		return nil, err
	}
	owned, err := Snapshot(files)
	if err != nil {
		return nil, err
	}
	return &Bundle{info, owned}, nil
}

// Snapshot validates all paths before any publication. Nil data means an empty
// file, never deletion. Omitted files are removed only when the publisher proves
// that they belong to this exact distribution and have not been manually edited.
func Snapshot(files []File) (map[string][]byte, error) {
	if len(files) > MaxFiles {
		return nil, safeerror.NewFault(fault.Invalid, "plugin file count exceeds its bound")
	}
	outputs := make(map[string][]byte, len(files))
	for _, file := range files {
		if _, exists := outputs[file.Path]; exists {
			return nil, safeerror.NewFault(fault.Duplicate, "plugin distribution repeats a file path")
		}
		outputs[file.Path] = file.Data
	}
	return publication.SnapshotDistribution(outputs)
}

// Info returns distribution metadata, or zero metadata for a nil bundle.
func (b *Bundle) Info() manifest.Distribution {
	if b == nil {
		return manifest.Distribution{}
	}
	return b.info
}

// Files returns file metadata sorted by path; a nil bundle returns nil.
func (b *Bundle) Files() []FileInfo {
	if b == nil {
		return nil
	}
	result := make([]FileInfo, 0, len(b.files))
	for name, data := range b.files {
		result = append(result, FileInfo{name, len(data)})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result
}

// Publish confines files to one existing selected output root. Different bundle
// owners, older releases, unowned files and edited owned files are refused. Check
// is read-only, including when recovery is pending. Failed publication can leave
// newly created empty directories; it never recursively deletes directories.
func (b *Bundle) Publish(ctx context.Context, dir string, check bool) (Report, error) {
	if b == nil || b.files == nil {
		return Report{}, safeerror.NewFault(fault.Invalid, "uninitialized plugin assets")
	}
	report, err := publication.PublishDistribution(ctx, dir, b.info, b.files, check)
	return Report{Written: report.Written, Removed: report.Removed}, err
}

// Recover is the shared publisher recovery entry point; the same operation is
// available through foundry generate --recover --dir <selected output root>.
func Recover(ctx context.Context, dir string) (Recovery, error) {
	if ctx == nil {
		return Recovery{}, safeerror.NewFault(fault.Invalid, "nil plugin publication context")
	}
	recovery, err := publication.Recover(ctx, dir)
	return Recovery(recovery), err
}

var bundles = foundation.NewCollection[*Bundle]("plugin.assets")

// Register contributes an already snapshotted bundle under the captured plugin
// owner/release. It performs no publication or filesystem reads.
func Register(r *foundation.Registrar, bundle *Bundle) error {
	declaration, ok := r.Plugin()
	if !ok || bundle == nil || bundle.files == nil || bundle.info.Plugin != declaration.ID || bundle.info.Release != declaration.Version {
		return safeerror.NewFault(fault.Invalid, "asset bundle differs from its plugin owner or release")
	}
	return foundation.Contribute(r, bundles, fmt.Sprintf("%q.%q", bundle.info.Plugin, bundle.info.Name), func(foundation.Resolver) (*Bundle, error) { return bundle, nil })
}

// Bundles returns immutable bundles registered in dependency order. Calling it
// on App.Services needs no boot or runtime infrastructure.
func Bundles(resolver foundation.Resolver) ([]*Bundle, error) {
	return foundation.Contributions(resolver, bundles)
}
