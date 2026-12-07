package secret_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/secret"
)

func TestExplicitRevealAndSafeBoundaries(t *testing.T) {
	value := secret.New("private-credential")
	if value.Reveal() != "private-credential" || value.IsZero() {
		t.Fatal("secret lost")
	}
	for _, format := range []string{"%s", "%v", "%+v", "%#v", "%q"} {
		if strings.Contains(fmt.Sprintf(format, value), "private-credential") {
			t.Fatal("format leaked secret")
		}
	}
	data, err := json.Marshal(struct{ Password secret.String }{value})
	if err != nil || strings.Contains(string(data), "private-credential") {
		t.Fatalf("JSON leaked secret: %s %v", data, err)
	}
	data, err = value.MarshalText()
	if err != nil || string(data) != secret.Redacted {
		t.Fatal("text exposed secret")
	}
	var parsed secret.String
	if err := parsed.UnmarshalText([]byte("input")); err != nil || parsed.Reveal() != "input" {
		t.Fatal("input decoding failed")
	}
	var zero secret.String
	if !zero.IsZero() || zero != secret.New("") {
		t.Fatal("zero value nonempty")
	}
	if parsed != secret.New("input") || parsed == value {
		t.Fatal("secrets no longer compare by their contents")
	}
}

// Every formatting verb, including ones that do not accept a string, must keep
// the secret out of the output. The failure message carries no output.
func TestSecretStringRedactsEveryFormattingVerb(t *testing.T) {
	const sentinel = "private-credential"
	value := secret.New(sentinel)
	var leaked []string
	for _, verb := range []string{"%d", "%t", "%f", "%e", "%g", "%b", "%o", "%O", "%c", "%U", "%p", "%x", "%X", "%#x", "%08d", "%+d", "%10.3d"} {
		for name, operand := range map[string]any{"value": value, "pointer": &value, "struct": struct{ Password secret.String }{value}, "slice": []secret.String{value}} {
			if strings.Contains(fmt.Sprintf(verb, operand), sentinel) {
				leaked = append(leaked, verb+" on "+name)
			}
		}
	}
	if len(leaked) > 0 {
		t.Fatalf("secret leaked under %d verb/operand combinations: %v", len(leaked), leaked)
	}
}

func TestSecretStringFormatterWritesOnlyMarker(t *testing.T) {
	value := secret.New("private-credential")
	for _, format := range []string{"%q", "%#x", "%08d", "%+d", "%10.3d"} {
		for _, operand := range []any{value, &value} {
			if got := fmt.Sprintf(format, operand); got != secret.Redacted {
				t.Errorf("%s changed the redaction marker for %T", format, operand)
			}
		}
	}
}
