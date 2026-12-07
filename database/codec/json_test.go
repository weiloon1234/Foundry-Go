package codec_test

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestJSONCodecSeparatesNullAndOwnsScan(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	c := codec.JSON[value.Nullable[payload]]()
	doc, err := value.NewJSON(value.Of(payload{Name: "typed"}))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := c.Bind(doc)
	if err != nil || c.ParameterType() != codec.TypeJSON {
		t.Fatal(encoded, err)
	}
	if got, err := c.Decode([]byte(encoded.(string))); err != nil || got != doc {
		t.Fatal(got, err)
	}
	current := doc
	for _, bad := range []any{nil, 42, `{"name":null}`, `{}`, `{"name":"ok","unknown":true}`} {
		if err := c.Scan(&current).Scan(bad); err == nil || current != doc {
			t.Fatal("invalid scan changed destination", err)
		}
	}
	if _, err := c.Bind(value.JSON[value.Nullable[payload]]{}); err == nil {
		t.Fatal("zero bound")
	}
	nullable := codec.Nullable(c)
	if got, err := nullable.Decode(nil); err != nil || !got.IsNull() {
		t.Fatal(got, err)
	}
	jsonNull, err := c.Decode("null")
	if err != nil || !jsonNull.IsJSONNull() {
		t.Fatal(jsonNull, err)
	}
	if bound, err := nullable.Bind(value.Of(jsonNull)); err != nil || bound != "null" {
		t.Fatal(bound, err)
	}
	if got, err := nullable.Decode("null"); err != nil || got.IsNull() {
		t.Fatal("JSON null became SQL NULL", err)
	}
}

func TestJSONCodecAppliesTheByteLimitToCompactScans(t *testing.T) {
	c := codec.JSON[[]string]()
	payload := strings.Repeat("x", value.JSONMaxBytes-len(`["","y"]`))
	compact := `["` + payload + `","y"]`
	rendered := `["` + payload + `", "y"]`
	for _, source := range []any{rendered, []byte(rendered)} {
		doc, err := c.Decode(source)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := doc.Text(); err != nil || got != compact {
			t.Fatal("scan did not preserve the compact document", err)
		}
	}
	oversized := `["` + payload + `x", "y"]`
	overRawLimit := strings.Repeat(" ", 2*value.JSONMaxBytes) + `[]`
	for _, source := range []any{oversized, []byte(oversized), overRawLimit, []byte(overRawLimit)} {
		if _, err := c.Decode(source); !errors.Is(err, fault.Invalid) {
			t.Fatal("scan accepted a document over its compact or raw limit", err)
		}
	}
}

type exitingJSONDecode struct{}

func (*exitingJSONDecode) UnmarshalJSON([]byte) error { runtime.Goexit(); return nil }

type panickingJSONDecode struct{}

func (*panickingJSONDecode) UnmarshalJSON([]byte) error { panic("private JSON callback") }

func TestTrustedJSONCodecStillContainsApplicationMethods(t *testing.T) {
	c1, c2 := codec.JSON[exitingJSONDecode](), codec.JSON[panickingJSONDecode]()
	var a value.JSON[exitingJSONDecode]
	var b value.JSON[panickingJSONDecode]
	_, decode1 := c1.Decode("{}")
	_, decode2 := c2.Decode("{}")
	for _, err := range []error{decode1, decode2, c1.Scan(&a).Scan("{}"), c2.Scan(&b).Scan("{}")} {
		if !errors.Is(err, fault.Panicked) || strings.Contains(fmt.Sprint(err), "private") {
			t.Fatal("JSON callback escaped the trusted codec")
		}
	}
	if a != (value.JSON[exitingJSONDecode]{}) || b != (value.JSON[panickingJSONDecode]{}) {
		t.Fatal("JSON failure published a value")
	}
}
