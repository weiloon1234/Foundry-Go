// Package manifest contains plugin declarations without importing application
// assembly or concrete features. Use package plugin when implementing a plugin.
package manifest

import (
	semver "github.com/Masterminds/semver/v3"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// FrameworkVersion is the plugin API compatibility version of this framework
// release. It is independent of the Go toolchain and plugin payload versions.
const FrameworkVersion Version = "0.1.0"

// ID identifies a plugin.
type ID string

// Version identifies a plugin release version.
type Version string

// Requirement expresses a plugin or framework version constraint.
type Requirement string

// Validate checks that the plugin identifier is semantic.
func (id ID) Validate() error {
	if !identifier.Semantic(string(id)) {
		return safeerror.NewFault(fault.Invalid, "plugin requires a semantic ID")
	}
	return nil
}

func (v Version) parse() (*semver.Version, error) {
	if len(v) == 0 || len(v) > 256 {
		return nil, safeerror.NewFault(fault.Invalid, "plugin version exceeds its declaration bound or is empty")
	}
	parsed, err := semver.StrictNewVersion(string(v))
	if err != nil {
		return nil, safeerror.NewFault(fault.Invalid, "plugin version must be a full semantic version")
	}
	return parsed, nil
}

// Validate checks that the version can be parsed.
func (v Version) Validate() error { _, err := v.parse(); return err }

// Compare uses semantic precedence, ignoring build metadata.
func (v Version) Compare(other Version) (int, error) {
	left, err := v.parse()
	if err != nil {
		return 0, err
	}
	right, err := other.parse()
	if err != nil {
		return 0, err
	}
	return left.Compare(right), nil
}

func (r Requirement) parse() (*semver.Constraints, error) {
	if len(r) == 0 || len(r) > 1024 || strings.TrimSpace(string(r)) != string(r) {
		return nil, safeerror.NewFault(fault.Invalid, "plugin requirement is empty or exceeds its declaration bound")
	}
	for _, character := range r {
		if character < ' ' || character > '~' {
			return nil, safeerror.NewFault(fault.Invalid, "plugin requirements use printable ASCII")
		}
	}
	parsed, err := semver.NewConstraint(string(r))
	if err != nil {
		return nil, safeerror.NewFault(fault.Invalid, "invalid plugin version requirement")
	}
	return parsed, nil
}

// Validate checks that the version requirement can be parsed.
func (r Requirement) Validate() error { _, err := r.parse(); return err }

// Accepts supports semantic ranges, including caret, tilde and comparisons.
// Prereleases require an explicit prerelease comparator in the matching range.
func (r Requirement) Accepts(v Version) (bool, error) {
	constraint, err := r.parse()
	if err != nil {
		return false, err
	}
	version, err := v.parse()
	if err != nil {
		return false, err
	}
	return constraint.Check(version), nil
}

// Dependency declares a plugin dependency and its version requirement.
type Dependency struct {
	// ID names a plugin that must also be installed; it registers and boots before the dependent plugin.
	ID ID `json:"id"`
	// Version is the range the installed dependency's version must satisfy, or the build fails.
	Version Requirement `json:"version"`
}

// Manifest is copied at registration. Description is display-only; identity,
// compatibility and dependencies are validated before any registration callback.
type Manifest struct {
	// ID is unique among installed plugins: lowercase letters, digits, "_", "." or "-", starting with a letter or
	// digit, at most 128 bytes.
	ID ID `json:"id"`
	// Version is this plugin's release as a full semantic version, for example "1.2.0".
	Version Version `json:"version"`
	// Framework is the range that FrameworkVersion, the plugin API version and not the framework release tag, must
	// satisfy, for example "^0.1.0".
	Framework Requirement `json:"framework"`
	// Description is optional text of at most 4096 bytes of UTF-8 without NUL.
	Description string `json:"description,omitempty"`
	// ConfigNamespace optionally declares a full plugins.* namespace when the
	// semantic ID cannot be used as a configuration key (for example a hyphen).
	ConfigNamespace string `json:"config_namespace,omitempty"`
	// Dependencies lists the plugins this one requires, at most 256 with no repeated ID.
	Dependencies []Dependency `json:"dependencies,omitempty"`
}

// Snapshot returns a manifest copy with an independent dependency slice.
func (m Manifest) Snapshot() Manifest { m.Dependencies = slices.Clone(m.Dependencies); return m }

// Namespace returns the exact configuration prefix; IDs are never sanitized.
func (m Manifest) Namespace() (string, error) {
	namespace := m.ConfigNamespace
	if namespace == "" {
		namespace = "plugins." + string(m.ID)
	}
	if err := config.ValidateNamespace(namespace); err != nil {
		return "", err
	}
	if !strings.HasPrefix(namespace, "plugins.") {
		return "", safeerror.NewFault(fault.Invalid, "plugin configuration must use the plugins namespace")
	}
	return namespace, nil
}

// Validate checks manifest identities, requirements, namespace, declaration bounds, and duplicate
// dependencies.
func (m Manifest) Validate() error {
	if err := m.ID.Validate(); err != nil {
		return err
	}
	if err := m.Version.Validate(); err != nil {
		return err
	}
	if err := m.Framework.Validate(); err != nil {
		return err
	}
	if m.ConfigNamespace != "" {
		if _, err := m.Namespace(); err != nil {
			return err
		}
	}
	if len(m.Description) > 4096 || !utf8.ValidString(m.Description) || strings.ContainsRune(m.Description, 0) || len(m.Dependencies) > 256 {
		return safeerror.NewFault(fault.Invalid, "plugin manifest exceeds its declaration bounds")
	}
	seen := make(map[ID]bool, len(m.Dependencies))
	for _, dependency := range m.Dependencies {
		if err := dependency.ID.Validate(); err != nil {
			return err
		}
		if err := dependency.Version.Validate(); err != nil {
			return err
		}
		if seen[dependency.ID] {
			return safeerror.NewFault(fault.Duplicate, "duplicate dependency in plugin "+string(m.ID))
		}
		seen[dependency.ID] = true
	}
	return nil
}
