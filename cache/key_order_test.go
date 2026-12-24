package cache

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/keyspace"
)

// Batch order is the order of the rendered addresses, which adapters and Redis
// scripts rely on; comparing without rendering must not change it.
func TestCompareEntryKeysMatchesRenderedOrder(t *testing.T) {
	var keys []EntryKey
	for _, ns := range []keyspace.Namespace{{Application: "a", Environment: "b"}, {Application: "a-b", Environment: "b"}, {Application: "a", Environment: "c"}} {
		for _, name := range []Name{"x", "x.y", "x-y", "xy"} {
			for i := range 20 {
				k, err := NewEntryKey(ns, name, strings.Repeat("k", i+1))
				if err != nil {
					t.Fatal(err)
				}
				keys = append(keys, k)
			}
		}
		k, _ := NewNamespaceTagKey(ns)
		keys = append(keys, k)
	}
	keys = append(keys, EntryKey{})
	for range 20000 {
		a, b := keys[rand.IntN(len(keys))], keys[rand.IntN(len(keys))]
		if got, want := compareEntryKeys(a, b), strings.Compare(a.String(), b.String()); got != want {
			t.Fatal(a.String(), b.String(), got, want)
		}
	}
}
