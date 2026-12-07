package keyspace_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

func TestNamespaceComponentSyntax(t *testing.T) {
	for _, name := range []string{"a", "App.v2_prod-9", strings.Repeat("a", 128)} {
		if !keyspace.ValidName(name) {
			t.Errorf("rejected namespace component %q", name)
		}
	}
	for _, name := range []string{"", "prod:test", "prod/test", "prod test", "製品", strings.Repeat("a", 129)} {
		if keyspace.ValidName(name) {
			t.Errorf("accepted namespace component %q", name)
		}
		for _, ns := range []keyspace.Namespace{
			{Application: name, Environment: "prod"},
			{Application: "app", Environment: name},
		} {
			if err := ns.Validate(); !errors.Is(err, fault.Invalid) {
				t.Errorf("Validate(%+v) = %v, want invalid", ns, err)
			}
		}
	}
	if err := (keyspace.Namespace{Application: "App.v2", Environment: "prod-9"}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyCodecsPreserveStringsAndIntegerExtremes(t *testing.T) {
	type name string
	type signedID int64
	type unsignedID uint64

	const literal = name("tenant:order/1")
	if got, err := keyspace.StringKeys[name]().Encode(literal); got != string(literal) || err != nil {
		t.Errorf("string key = %q, %v", got, err)
	}
	if got, err := keyspace.SignedKeys[signedID]().Encode(math.MinInt64); got != "-9223372036854775808" || err != nil {
		t.Errorf("signed key = %q, %v", got, err)
	}
	if got, err := keyspace.UnsignedKeys[unsignedID]().Encode(math.MaxUint64); got != "18446744073709551615" || err != nil {
		t.Errorf("unsigned key = %q, %v", got, err)
	}
	var zero keyspace.Codec[name]
	if got, err := zero.Encode(literal); got != "" || !errors.Is(err, fault.Invalid) {
		t.Errorf("zero codec = %q, %v, want invalid", got, err)
	}
}
