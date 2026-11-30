package clientcontracts_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"foundry.test/consumer/clientcontracts"
	"foundry.test/consumer/unions"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/openapi"
)

func TestConsumerContractsRenderStandaloneJSONSchema(t *testing.T) {
	catalog, err := clientcontracts.Catalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// Exercise the compiled guide example function directly.
	payloadRaw, err := clientcontracts.PayloadJSONSchema(t.Context(), catalog)
	if err != nil {
		t.Fatalf("PayloadJSONSchema failed: %v", err)
	}
	assertStandaloneJSONSchema(t, payloadRaw, "foundry.test/consumer/clientcontracts.Payload")

	// Payload carries label keys, so a nil catalog must be refused.
	payloadSchema, err := clientcontracts.PayloadJSON().Description()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openapi.JSONSchema(t.Context(), payloadSchema, nil); err == nil {
		t.Fatal("Payload JSONSchema accepted nil catalog despite declared label keys")
	}

	// Label-free generated consumer contracts render with a nil catalog.
	for name, describe := range map[string]func() (contract.Schema, error){
		"member":         clientcontracts.MemberJSON().Description,
		"owner_index":    clientcontracts.OwnerIndexJSON().Description,
		"payment_method": unions.PaymentMethodJSON().Description,
	} {
		t.Run(name, func(t *testing.T) {
			schema, err := describe()
			if err != nil {
				t.Fatal(err)
			}
			raw, err := openapi.JSONSchema(t.Context(), schema, nil)
			if err != nil {
				t.Fatalf("JSONSchema(%s) failed: %v", name, err)
			}
			assertStandaloneJSONSchema(t, raw, schema.Root)
			again, err := openapi.JSONSchema(t.Context(), schema, nil)
			if err != nil || !bytes.Equal(raw, again) {
				t.Fatalf("JSONSchema(%s) is not deterministic: %v", name, err)
			}
		})
	}
}

func assertStandaloneJSONSchema(t *testing.T, raw []byte, wantRoot contract.TypeID) {
	t.Helper()
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("decode JSON schema failed: %v", err)
	}
	if doc["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("unexpected $schema: %v", doc["$schema"])
	}
	if doc["x-foundry-type-id"] != string(wantRoot) {
		t.Fatalf("x-foundry-type-id = %v, want %q", doc["x-foundry-type-id"], wantRoot)
	}
	defs, _ := doc["$defs"].(map[string]any)
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			for k, v := range value {
				if k == "$ref" {
					ref, ok := v.(string)
					if !ok || !strings.HasPrefix(ref, "#/$defs/") {
						t.Fatalf("unexpected $ref: %v", v)
					}
					if defs[strings.TrimPrefix(ref, "#/$defs/")] == nil {
						t.Fatalf("dangling $ref: %q", ref)
					}
				}
				walk(v)
			}
		case []any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(doc)
}
