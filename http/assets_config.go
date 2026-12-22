package http

import (
	"io/fs"
	"maps"
	"path"
	"reflect"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// AssetPath is a relative slash-separated asset path. Empty identifies a mount
// root; one trailing slash identifies a directory. Download requires a file path.
type AssetPath string

// Validate checks the asset path's structure and optional trailing slash.
func (p AssetPath) Validate() error { _, _, err := assetPathParts(string(p)); return err }

// AssetExtension is a lowercase suffix including its leading dot, such as .css.
type AssetExtension string

// AssetSource is a declared local directory or caller-owned filesystem.
// The zero value is invalid. Construct it with DirectoryAssets or FilesystemAssets.
type AssetSource struct {
	directory  string
	filesystem fs.FS
}

// DirectoryAssets declares a directory source to open when assets start.
func DirectoryAssets(directory string) AssetSource { return AssetSource{directory: directory} }

// FilesystemAssets supports embed.FS and other concurrency-safe filesystems.
// The caller owns fsys; Foundry closes individual files. Only DirectoryAssets
// promises os.Root confinement. Files must implement io.ReadSeekCloser.
func FilesystemAssets(fsys fs.FS) AssetSource { return AssetSource{filesystem: fsys} }
func (s AssetSource) validate() error {
	if s.directory != "" {
		if s.filesystem != nil || strings.ContainsRune(s.directory, 0) || strings.TrimSpace(s.directory) != s.directory {
			return safeerror.NewFault(fault.Invalid, "invalid asset directory")
		}
		return nil
	}
	if s.filesystem == nil {
		return safeerror.NewFault(fault.Invalid, "assets require a source")
	}
	v := reflect.ValueOf(s.filesystem)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Interface, reflect.Chan:
		if v.IsNil() {
			return safeerror.NewFault(fault.Invalid, "assets require a non-nil filesystem")
		}
	}
	return nil
}

// AssetsConfig owns source, index, media and transfer policies. Start with
// DefaultAssetsConfig. Constructors snapshot Media; unknown suffixes use
// application/octet-stream, without consulting host MIME files or global state.
type AssetsConfig struct {
	// Source is where files are read from, built with DirectoryAssets or
	// FilesystemAssets. The zero value is refused.
	Source AssetSource
	// Index is the file served for a directory request: one file name without a
	// slash that the hidden-path policy allows. Empty treats a directory as missing.
	Index AssetPath
	// Media maps a lowercase extension to its Content-Type, with at most 64
	// entries. A file's extension is matched without regard to case.
	Media map[AssetExtension]MediaType
	// CacheControl is the Cache-Control value of files and directory redirects
	// served by a mount or asset fallback; empty sends none. A SPA uses
	// SPAConfig.CacheControl instead.
	CacheControl HeaderValue
	// Limits bounds the files and Range headers that mounts and SPAs serve. A larger
	// file answers 500, too many or too long ranges 400. The zero value is refused.
	Limits FileResponseLimits
	// AllowHidden serves paths that have a component starting with a dot. When
	// false they answer 404, except for a leading .well-known component itself.
	AllowHidden bool
}

// DefaultAssetsConfig returns an index.html policy with no-cache headers, default file
// limits and common media types.
func DefaultAssetsConfig(source AssetSource) AssetsConfig {
	return AssetsConfig{Source: source, Index: "index.html", CacheControl: "no-cache", Limits: DefaultFileResponseLimits(), Media: map[AssetExtension]MediaType{
		".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
		".json": "application/json", ".map": "application/json", ".webmanifest": "application/manifest+json", ".txt": "text/plain; charset=utf-8", ".xml": "application/xml",
		".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".ico": "image/vnd.microsoft.icon",
		".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf", ".wasm": "application/wasm", ".pdf": "application/pdf",
	}}
}

// Validate checks the source, response limits, cache headers, index policy and bounded
// media-type declarations.
func (c AssetsConfig) Validate() error {
	if err := c.Source.validate(); err != nil {
		return err
	}
	if err := c.Limits.Validate(); err != nil {
		return err
	}
	if err := c.CacheControl.Validate(); err != nil {
		return err
	}
	if c.Index != "" {
		if err := assetFilePath(c.Index); err != nil {
			return err
		}
		if strings.Contains(string(c.Index), "/") {
			return safeerror.NewFault(fault.Invalid, "directory index must be one filename")
		}
		if !c.allowed(string(c.Index)) {
			return safeerror.NewFault(fault.Invalid, "directory index is hidden by asset policy")
		}
	}
	if len(c.Media) > 64 {
		return safeerror.NewFault(fault.Invalid, "asset media declarations exceed limit")
	}
	for extension, media := range c.Media {
		text := string(extension)
		if len(text) < 2 || len(text) > 32 || text[0] != '.' {
			return safeerror.NewFault(fault.Invalid, "invalid asset extension")
		}
		for _, r := range text[1:] {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return safeerror.NewFault(fault.Invalid, "asset extension must be lowercase")
			}
		}
		if err := media.Validate(); err != nil {
			return err
		}
	}
	return nil
}
func (c AssetsConfig) snapshot() AssetsConfig { c.Media = maps.Clone(c.Media); return c }
func (c AssetsConfig) media(name string) MediaType {
	if media, ok := c.Media[AssetExtension(strings.ToLower(path.Ext(name)))]; ok {
		return media
	}
	return "application/octet-stream"
}
func (c AssetsConfig) allowed(name string) bool {
	if c.AllowHidden {
		return true
	}
	for i, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") && !(i == 0 && part == ".well-known") {
			return false
		}
	}
	return true
}
func assetPathParts(text string) (string, bool, error) {
	trailing := strings.HasSuffix(text, "/")
	name := strings.TrimSuffix(text, "/")
	if strings.HasPrefix(text, "/") || len(text) > 4096 || strings.Contains(text, "\\") || name == "." || name != "" && !fs.ValidPath(name) {
		return "", false, safeerror.NewFault(fault.Invalid, "invalid relative asset path")
	}
	if err := validateParameterText(name, true); err != nil {
		return "", false, err
	}
	return name, trailing, nil
}
func assetFilePath(name AssetPath) error {
	text, dir, err := assetPathParts(string(name))
	if err != nil {
		return err
	}
	if text == "" || dir {
		return safeerror.NewFault(fault.Invalid, "asset file requires a non-directory path")
	}
	return nil
}
