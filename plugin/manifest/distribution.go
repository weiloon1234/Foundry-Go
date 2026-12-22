package manifest

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// DistributionKind identifies a plugin distribution category.
type DistributionKind string

const (
	// Assets marks a fixed asset bundle, built by assets.New.
	Assets DistributionKind = "assets"
	// Scaffold marks the files of a typed scaffold renderer, built by scaffold.New.
	Scaffold DistributionKind = "scaffold"
)

// Distribution identifies one independently published bundle. Its ownership is
// stable across releases; a different plugin, kind or name is a different owner.
type Distribution struct {
	// Plugin is the ID of the publishing plugin.
	Plugin ID `json:"plugin"`
	// Release is the plugin version; publishing over files of a higher release is refused.
	Release Version `json:"release"`
	// Kind is Assets or Scaffold; any other value is refused.
	Kind DistributionKind `json:"kind"`
	// Name is the bundle or scaffold ID within the plugin, a semantic identifier.
	Name string `json:"name"`
}

// Validate validates the plugin, release, distribution kind, and semantic name.
func (d Distribution) Validate() error {
	if err := d.Plugin.Validate(); err != nil {
		return err
	}
	if err := d.Release.Validate(); err != nil {
		return err
	}
	if (d.Kind != Assets && d.Kind != Scaffold) || !identifier.Semantic(d.Name) {
		return safeerror.NewFault(fault.Invalid, "invalid plugin distribution identity")
	}
	return nil
}

// SameOwner reports whether plugin, kind, and name match, regardless of release.
func (d Distribution) SameOwner(other Distribution) bool {
	return d.Plugin == other.Plugin && d.Kind == other.Kind && d.Name == other.Name
}
