package console

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReadPasswordBoundsOneLine(t *testing.T) {
	for _, input := range []string{"long-enough-password", "long-enough-password\n", "long-enough-password\r\n"} {
		if _, err := ReadPassword(t.Context(), strings.NewReader(input)); err != nil {
			t.Fatalf("%q: %v", input, err)
		}
	}
	for _, input := range []string{"first\nsecond", "long-enough-password\n\n", strings.Repeat("x", 1<<20)} {
		if _, err := ReadPassword(t.Context(), strings.NewReader(input)); err == nil {
			t.Fatal("unbounded or multi-line password accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadPassword(ctx, strings.NewReader("long-enough-password")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
