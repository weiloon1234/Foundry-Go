package diagnostics

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
)

func TestPublicReadinessDoesNotPublishAResultAfterShutdown(t *testing.T) {
	probes, err := health.NewRegistry(health.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	runtime, err := prepare(DefaultConfig(), probes)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, cancel := context.WithCancel(t.Context())
	defer cancel()
	runtime.lifetime = lifetime
	computed, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	runtime.state = func() foundation.State {
		// The last state read in Readiness has already observed Running.
		if reads.Add(1) == 3 {
			close(computed)
			<-release
		}
		return foundation.Running
	}
	cache := &readinessCache{runtime: runtime, ttl: DefaultReadinessCache}
	ready := make(chan bool, 1)
	go func() { ready <- cache.ready(t.Context()) }()
	<-computed
	cache.mu.Lock()
	flight := cache.flight
	cache.mu.Unlock()
	cancel()
	close(release)
	<-flight
	if <-ready || cache.value || !cache.checked.IsZero() {
		t.Fatal("a readiness result finished after shutdown and was served or cached")
	}
}
