package diagnostics

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/maintenance"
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
		// The third read follows a successful check and precedes publication.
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
	if flight == nil {
		t.Fatal("the healthy dependency result was already published")
	}
	<-flight
	if <-ready || cache.value || !cache.checked.IsZero() {
		t.Fatal("a successful dependency result was served or cached after shutdown")
	}
}

func TestPublicReadinessDoesNotPublishWhenShutdownCancelsProbe(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "storage", Check: func(context.Context) error {
		close(started)
		<-release
		return nil
	}})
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
	runtime.state = func() foundation.State { return foundation.Running }
	cache := &readinessCache{runtime: runtime, ttl: DefaultReadinessCache}
	ready := make(chan bool, 1)
	go func() { ready <- cache.ready(t.Context()) }()
	<-started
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

func TestPublicReadinessSkipsRefreshPausedAfterScheduling(t *testing.T) {
	t.Run("stays paused", func(t *testing.T) { testPublicReadinessSkippedRefresh(t, false) })
	t.Run("resumes before answer", func(t *testing.T) { testPublicReadinessSkippedRefresh(t, true) })
}

func testPublicReadinessSkippedRefresh(t *testing.T, resume bool) {
	t.Helper()
	var checks atomic.Int32
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "storage", Check: func(context.Context) error {
		checks.Add(1)
		return fault.Internal
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	runtime, err := prepare(DefaultConfig(), probes)
	if err != nil {
		t.Fatal(err)
	}
	runtime.lifetime = t.Context()
	runtime.gate = &maintenance.Gate{}
	checkingAdmission, release := make(chan struct{}), make(chan struct{})
	checkingAnswer, releaseAnswer := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	runtime.state = func() foundation.State {
		switch reads.Add(1) {
		case 2:
			close(checkingAdmission)
			<-release
		case 3:
			// The skipped refresh completed. Pause the request before it
			// observes live maintenance state for its answer.
			close(checkingAnswer)
			<-releaseAnswer
		}
		return foundation.Running
	}
	previous := time.Now().Add(-2 * DefaultReadinessCache)
	cache := &readinessCache{runtime: runtime, ttl: DefaultReadinessCache, value: true, checked: previous}
	ready := make(chan bool, 1)
	go func() { ready <- cache.ready(t.Context()) }()
	<-checkingAdmission
	err = runtime.gate.Set(true)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	<-checkingAnswer
	if resume {
		err = runtime.gate.Set(false)
	}
	close(releaseAnswer)
	if err != nil {
		t.Fatal(err)
	}
	answer := <-ready
	if resume {
		if answer || checks.Load() != 1 || cache.value || !cache.checked.After(previous) {
			t.Fatal("resumed request did not refresh the expired healthy result")
		}
	} else if answer || checks.Load() != 0 || !cache.value || cache.checked != previous {
		t.Fatal("paused refresh probed dependencies, changed the cached result or reported readiness")
	}
}
