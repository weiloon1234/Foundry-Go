//go:build !race

package cache_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/internal/allocbudget"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

var cacheAllocationBudgets = map[string]allocbudget.Budget{
	"memory_hit": {Allocs: 89, Bytes: 5399},
}

func TestMemoryCacheHitAllocations(t *testing.T) {
	s, _, _ := store(t, nil)
	c, err := cache.Define("allocations", keyspace.StringKeys[userKey](), cache.JSON[profile]()).Bind(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Put(t.Context(), "42", profile{Name: "member", Scores: []int{1, 2}}, cache.Forever()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	allocs, bytes := allocbudget.Measure(500, func() {
		got, found, err := c.Get(ctx, "42")
		if err != nil || !found || got.Name != "member" {
			t.Fatal("cache miss", found, err)
		}
	})
	allocbudget.Check(t, cacheAllocationBudgets["memory_hit"], allocs, bytes)
}
