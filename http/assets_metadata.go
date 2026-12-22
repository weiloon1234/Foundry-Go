package http

import "slices"

// AssetRouteInfo describes a framework file boundary without inventing a JSON
// DTO. It never exposes a local directory or a filesystem implementation.
type AssetRouteInfo struct {
	// Prefix is the URL prefix the files are served under, "/" for the root.
	Prefix string `json:"prefix"`
	// Index is AssetsConfig.Index, the directory index, for a mount and the entry
	// file SPAConfig.Index for a SPA. Empty means none.
	Index AssetPath `json:"index,omitempty"`
	// File lists the media types the files can be sent as and reports range support.
	File FileResponseInfo `json:"file"`
	// Fallback is true for a SPA or an asset fallback, which answer requests that
	// ordinary routing does not; false for a plain mount.
	Fallback bool `json:"fallback"`
	// Excluded holds a SPA's SPAConfig.Exclude prefixes. It is empty for mounts and
	// asset fallbacks; see RouteInfo.FallbackDetails for the latter.
	Excluded []string `json:"excluded,omitempty"`
}

func (a *Assets) description(prefix string) AssetRouteInfo {
	seen := map[MediaType]bool{"application/octet-stream": true}
	for _, media := range a.config.Media {
		seen[MediaType(normalizedFileMedia(media))] = true
	}
	media := make([]MediaType, 0, len(seen))
	for value := range seen {
		media = append(media, value)
	}
	slices.Sort(media)
	if prefix == "" {
		prefix = "/"
	}
	return AssetRouteInfo{Prefix: prefix, Index: a.config.Index, File: FileResponseInfo{MediaTypes: media, Seekable: true}}
}
func (i AssetRouteInfo) clone() AssetRouteInfo {
	i.File.MediaTypes = slices.Clone(i.File.MediaTypes)
	i.Excluded = slices.Clone(i.Excluded)
	return i
}
