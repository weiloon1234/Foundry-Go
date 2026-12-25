package failuretext

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type panickingText struct{ exit bool }

func (e panickingText) Error() string {
	if e.exit {
		runtime.Goexit()
	}
	panic("private panic")
}

func TestTextJoinsDistinctMessagesWithinBounds(t *testing.T) {
	cause := errors.New("connection refused")
	text := Text(safeerror.WrapFault(fault.Internal, "send invoice", fmt.Errorf("load page: %w", cause)))
	if !strings.Contains(text, "load page: connection refused") || strings.Count(text, "connection refused") != 1 {
		t.Fatal("unexpected text", text)
	}
	if long := Text(errors.New(strings.Repeat("é", maxBytes))); len(long) > maxBytes {
		t.Fatal("text is unbounded", len(long))
	}
	for _, hostile := range []error{panickingText{}, panickingText{exit: true}, errors.Join(errors.New("kept"), panickingText{})} {
		text := Text(hostile)
		if !strings.Contains(text, "(error text unavailable)") || strings.Contains(text, "private panic") {
			t.Fatal("failing Error method was not contained", text)
		}
	}
}
