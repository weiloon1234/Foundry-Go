package websocket

import (
	"strings"
	"testing"
)

func TestClusterHistoryLimitsAreValidatedByTheSharedRanges(t *testing.T) {
	config := DefaultClusterConfig(testNamespace())
	if config.MaxHistoryScopes != DefaultMaxHistoryScopes || config.MaxHistoryBytes != DefaultMaxHistoryBytes || config.Validate() != nil {
		t.Fatal("cluster defaults are not the shared defaults", config.MaxHistoryScopes, config.MaxHistoryBytes)
	}
	for name, edit := range map[string]func(*ClusterConfig){
		"no scopes":      func(c *ClusterConfig) { c.MaxHistoryScopes = 0 },
		"too many":       func(c *ClusterConfig) { c.MaxHistoryScopes = maxHistoryScopes + 1 },
		"tiny budget":    func(c *ClusterConfig) { c.MaxHistoryBytes = minHistoryBytes - 1 },
		"huge budget":    func(c *ClusterConfig) { c.MaxHistoryBytes = maxHistoryBytes + 1 },
		"zero budget":    func(c *ClusterConfig) { c.MaxHistoryBytes = 0 },
		"negative scope": func(c *ClusterConfig) { c.MaxHistoryScopes = -1 },
	} {
		invalid := config
		edit(&invalid)
		if invalid.Validate() == nil {
			t.Fatal("invalid history limit accepted: " + name)
		}
	}
	for _, edit := range []func(*ClusterConfig){
		func(c *ClusterConfig) { c.MaxHistoryScopes = maxHistoryScopes },
		func(c *ClusterConfig) { c.MaxHistoryBytes = minHistoryBytes },
		func(c *ClusterConfig) { c.MaxHistoryBytes = maxHistoryBytes },
	} {
		edge := config
		edit(&edge)
		if err := edge.Validate(); err != nil {
			t.Fatal("a bound of the range was refused", err)
		}
	}
}

func TestMaximumEnvelopeTailIsTheLongestTheAdapterCanProduce(t *testing.T) {
	if !strings.HasPrefix(maxClusterEnvelopeTail, `,"epoch":"`+strings.Repeat("f", 32)+`","rev":9007199254740991,"prev_rev":9007199254740991}`) || len(maxClusterEnvelopeTail) != len(clusterEnvelopeTail)-6+32+16+16 {
		t.Fatal("the longest tail changed", maxClusterEnvelopeTail)
	}
	if strings.Count(clusterEnvelopeTail, "%s") != 3 || strings.Count(clusterEnvelopeTail, "%") != 3 {
		t.Fatal("the tail must hold exactly three string verbs")
	}
}
