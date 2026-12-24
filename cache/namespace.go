package cache

import (
	"bytes"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/keyaddress"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Name identifies a declared cache family within an application/environment.
type Name string

// MaxKeyBytes is the highest allowed Config.MaxKeyBytes; a longer logical key is refused before
// hashing.
const MaxKeyBytes = keyspace.MaxKeyBytes

func validName(name string) bool { return keyspace.ValidName(name) }

// EntryKey is the explicit backend address boundary. Adapters must retain its
// complete namespace. Applications use their typed Cache to construct addresses.
type EntryKey struct {
	address      keyaddress.Address
	namespaceTag bool
}

// NewEntryKey is intended for adapter authors. Codecs must distinguish semantic keys.
func NewEntryKey(namespace keyspace.Namespace, name Name, logical string) (EntryKey, error) {
	address, err := keyaddress.New(namespace, string(name), logical)
	return EntryKey{address: address}, err
}

// Validate returns fault.Invalid for an uninitialized address.
func (k EntryKey) Validate() error { return k.address.Validate() }

// Namespace returns the application and environment namespace.
func (k EntryKey) Namespace() keyspace.Namespace { return k.address.Namespace }

// Name returns the declared cache family name.
func (k EntryKey) Name() Name { return Name(k.address.Name) }

// String returns the physical address, including the namespace and cache feature prefix.
func (k EntryKey) String() string {
	if k.namespaceTag {
		return k.address.String(NamespaceKeyFeature)
	}
	return k.address.String(KeyFeature)
}

// NewNamespaceTagKey returns the reserved adapter metadata address for a complete
// cache namespace. Its feature prefix cannot collide with application cache/tag
// declarations. Applications call Store.Invalidate instead of managing versions.
func NewNamespaceTagKey(namespace keyspace.Namespace) (EntryKey, error) {
	key, err := NewEntryKey(namespace, "generation", "v1")
	key.namespaceTag = true
	return key, err
}

// compareEntryKeys orders two keys as strings.Compare of their String results,
// which is the canonical batch order. Keys of one family differ only in their
// hash, whose hexadecimal form sorts like the bytes, so no address is rendered.
func compareEntryKeys(a, b EntryKey) int {
	if a.namespaceTag == b.namespaceTag && a.address.Name == b.address.Name && a.address.Namespace == b.address.Namespace &&
		a.Validate() == nil && b.Validate() == nil {
		return bytes.Compare(a.address.Hash[:], b.address.Hash[:])
	}
	return strings.Compare(a.String(), b.String())
}

// Physical address families include the namespace generation metadata used by tags.
const (
	// KeyFeature names the physical key family of entries and application tag versions, as in
	// foundry:cache:v1:<application>:<environment>:<family>:<hash>.
	KeyFeature keyspace.Feature = "cache"
	// NamespaceKeyFeature names the separate key family of the namespace version that Store.Invalidate
	// rotates. Key cleanup and access rules for a cache must cover it as well as KeyFeature.
	NamespaceKeyFeature keyspace.Feature = "cache-namespace"
)
