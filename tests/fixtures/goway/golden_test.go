package goway_test

import (
	"testing"
)

// Both workloads use public terminals and the same driver responses. The transcript
// includes SQL, bindings, every persisted value and explicitly loaded relation slots.
func TestOldAndNewDataLayersAgree(t *testing.T) {
	current := &goldenCapture{}
	newGolden{current}.run()
	if current.statements != 56 {
		t.Fatalf("executed %d statements, want all 56", current.statements)
	}
	if !oracleEqual(t, "golden/1", current.output.String()) {
		t.Fatal("frozen legacy SQL, bindings or hydration differs")
	}
}
