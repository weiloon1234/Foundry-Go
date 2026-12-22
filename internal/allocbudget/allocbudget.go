// Package allocbudget measures and enforces the allocation ceilings of ordinary
// framework paths. Race instrumentation changes the counts, so its callers build
// their tests with !race.
package allocbudget

import (
	"runtime"
	"testing"
)

// Budget is the ceiling of one path: a hard allocation count and a sampled byte
// baseline with 15% headroom. A zero budget is unmeasured and always fails.
type Budget struct{ Allocs, Bytes int }

// Measure reports allocations and bytes per run, after one warm-up run. Bytes
// are read between the warm-up and the last measured run, inside AllocsPerRun's
// single-P interval, so both metrics cover the same work.
func Measure(runs int, run func()) (allocs, bytes float64) {
	var before, after runtime.MemStats
	i := 0
	allocs = testing.AllocsPerRun(runs, func() {
		run()
		switch i {
		case 0:
			runtime.ReadMemStats(&before)
		case runs:
			runtime.ReadMemStats(&after)
		}
		i++
	})
	return allocs, float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// ByteCeiling returns a sampled byte baseline plus its 15% headroom.
func ByteCeiling(baseline int) float64 { return float64((baseline*115 + 99) / 100) }

// Check fails the test when a measurement exceeds its budget.
func Check(t testing.TB, budget Budget, allocs, bytes float64) {
	t.Helper()
	t.Logf("%.0f allocations, %.1f bytes per operation", allocs, bytes)
	if budget.Allocs <= 0 || budget.Bytes <= 0 {
		t.Fatalf("allocation budget is not set; measured %.0f allocations, %.0f bytes", allocs, bytes)
	}
	if allocs > float64(budget.Allocs) {
		t.Errorf("%.0f allocations, main budget is %d", allocs, budget.Allocs)
	}
	if bytes > ByteCeiling(budget.Bytes) {
		t.Errorf("%.1f bytes exceeds the main baseline %d plus 15%% tolerance", bytes, budget.Bytes)
	}
}
