package safeerror

import (
	"errors"
	"testing"
)

// Closing the rows returns the read error a second time. It must not be reported twice.
func TestJoinReportsACarriedFailureOnce(t *testing.T) {
	read := Owned("read failed", errors.New("private"))
	outer := Prefix("column users.settings", read)
	if joined := Join("operation failed", outer, read); joined != outer {
		t.Fatalf("a repeated failure was reported again: %q", joined)
	}
	other := Owned("close failed", errors.New("private"))
	joined := Join("operation failed", outer, read, other, nil)
	if joined.Error() != "column users.settings: read failed\nclose failed" || !errors.Is(joined, read) || !errors.Is(joined, other) {
		t.Fatalf("a failure was lost: %q", joined)
	}
	if same := errors.New("plain"); Join("operation failed", same, same).Error() != "plain\nplain" {
		t.Fatal("an application error was inspected")
	}
}
