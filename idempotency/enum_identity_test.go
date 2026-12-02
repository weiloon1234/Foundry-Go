package idempotency

import (
	"errors"
	"reflect"
	"testing"
)

func TestInvalidKeyRetainsEnumIdentity(t *testing.T) {
	_, err := ParseKey("")
	var code Code
	if !errors.As(err, &code) || code != BadKey {
		t.Fatal("idempotency enum identity lost")
	}
}

func TestResultFailureSourceStorage(t *testing.T) {
	if size := reflect.TypeFor[Result[struct{}]]().Size(); reflect.TypeFor[uintptr]().Size() == 8 && size != 32 {
		t.Fatalf("result size %d, main footprint 32", size)
	}
	for source, want := range map[failureSource]Code{
		noFailure: "", badKeyFailure: BadKey, mismatchFailure: Mismatch,
		inProgressFailure: InProgress, capacityFailure: Capacity, unavailableFailure: Unavailable,
	} {
		got, ok := (Result[struct{}]{failure: source}).FailureSource()
		if got != want || ok != (want != "") {
			t.Fatalf("source %d returned %q, %t; want %q", source, got, ok, want)
		}
	}
}
