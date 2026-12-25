package nilvalue

import (
	"errors"
	"testing"
)

type list []int

func TestIs(t *testing.T) {
	var none error
	for name, value := range map[string]any{
		"nil": nil, "interface": none, "pointer": (*int)(nil), "map": map[string]int(nil), "slice": list(nil),
		"function": (func())(nil), "channel": (chan int)(nil),
	} {
		if !Is(value) {
			t.Errorf("nil %s was not recognized", name)
		}
	}
	for name, value := range map[string]any{
		"error": errors.New("set"), "pointer": new(int), "map": map[string]int{}, "slice": list{}, "function": func() {},
		"channel": make(chan int), "number": 0, "text": "", "struct": struct{ Next *int }{},
	} {
		if Is(value) {
			t.Errorf("empty or set %s counted as nil", name)
		}
	}
}
