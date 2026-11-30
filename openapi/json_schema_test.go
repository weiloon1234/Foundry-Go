package openapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/value"
)

const wantJSONSchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// referenceCutJSONSchema is the specification helper: build a manifest for one
// schema, render OpenAPI, cut the root component out, rewrite component refs to
// #/$defs/, and keep only the $defs entries reachable from the root through $ref.
func referenceCutJSONSchema(t *testing.T, schema contract.Schema, catalog *i18n.Catalog) []byte {
	t.Helper()
	source, err := manifest.Build(t.Context(), manifest.Sources{Schemas: []contract.Schema{schema}, Catalog: catalog})
	if err != nil {
		t.Fatalf("manifest.Build failed: %v", err)
	}
	raw, err := openapi.Render(source, openapi.Options{Title: "MCP tool", APIVersion: "1"})
	if err != nil {
		t.Fatalf("openapi.Render failed: %v", err)
	}
	doc := decodeJSONObject(t, raw)
	components := doc["components"].(map[string]any)
	allSchemas := components["schemas"].(map[string]any)

	var rootComponent map[string]any
	for _, entry := range allSchemas {
		component := entry.(map[string]any)
		if component["x-foundry-type-id"] == string(schema.Root) {
			rootComponent = component
			break
		}
	}
	if rootComponent == nil {
		t.Fatalf("root component %q not found in OpenAPI output", schema.Root)
	}

	rewrittenAll := make(map[string]any, len(allSchemas))
	for name, entry := range allSchemas {
		rewrittenAll[name] = rewriteComponentRefs(entry)
	}
	top := maps.Clone(rewriteComponentRefs(rootComponent).(map[string]any))
	top["$schema"] = wantJSONSchemaDialect

	reachable := make(map[string]bool)
	queue := directDefRefs(top)
	for len(queue) != 0 {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if reachable[name] {
			continue
		}
		reachable[name] = true
		target, exists := rewrittenAll[name]
		if !exists {
			t.Fatalf("reference helper found dangling ref %q", name)
		}
		queue = append(queue, directDefRefs(target)...)
	}
	if len(reachable) != 0 {
		defs := make(map[string]any, len(reachable))
		for name := range reachable {
			defs[name] = rewrittenAll[name]
		}
		top["$defs"] = defs
	}
	encoded, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(encoded, '\n')
}

func rewriteComponentRefs(node any) any {
	switch value := node.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(value))
		for k, v := range value {
			if k == "$ref" {
				if ref, ok := v.(string); ok {
					cloned[k] = strings.Replace(ref, "#/components/schemas/", "#/$defs/", 1)
					continue
				}
			}
			if k == "discriminator" {
				if disc, ok := v.(map[string]any); ok {
					clonedDisc := maps.Clone(disc)
					if mapping, ok := disc["mapping"].(map[string]any); ok {
						clonedMap := make(map[string]any, len(mapping))
						for tag, target := range mapping {
							if ref, ok := target.(string); ok {
								clonedMap[tag] = strings.Replace(ref, "#/components/schemas/", "#/$defs/", 1)
							} else {
								clonedMap[tag] = target
							}
						}
						clonedDisc["mapping"] = clonedMap
					}
					cloned[k] = clonedDisc
					continue
				}
			}
			cloned[k] = rewriteComponentRefs(v)
		}
		return cloned
	case []any:
		cloned := make([]any, len(value))
		for i, item := range value {
			cloned[i] = rewriteComponentRefs(item)
		}
		return cloned
	default:
		return value
	}
}

func directDefRefs(node any) []string {
	var refs []string
	var walk func(any)
	walk = func(current any) {
		switch value := current.(type) {
		case map[string]any:
			for k, v := range value {
				if k == "$ref" {
					if ref, ok := v.(string); ok {
						if name, cut := strings.CutPrefix(ref, "#/$defs/"); cut {
							refs = append(refs, name)
						}
					}
					continue
				}
				walk(v)
			}
		case []any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(node)
	return refs
}

func decodeJSONObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("decode JSON failed: %v\n%s", err, data)
	}
	return doc
}

// objectKeyOrder extracts top-level and "$defs" member key orders directly from
// the wire JSON token stream to verify deterministic byte ordering.
func objectKeyOrder(t *testing.T, data []byte) (rootKeys, defsKeys []string) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	tok, err := decoder.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("expected top-level object: %v %v", tok, err)
	}
	for decoder.More() {
		keyTok, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		key := keyTok.(string)
		rootKeys = append(rootKeys, key)
		if key == "$defs" {
			open, err := decoder.Token()
			if err != nil || open != json.Delim('{') {
				t.Fatalf("expected $defs object: %v %v", open, err)
			}
			for decoder.More() {
				defKeyTok, err := decoder.Token()
				if err != nil {
					t.Fatal(err)
				}
				defsKeys = append(defsKeys, defKeyTok.(string))
				var skip json.RawMessage
				if err := decoder.Decode(&skip); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := decoder.Token(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		t.Fatal(err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		t.Fatalf("unexpected trailing token: %v", err)
	}
	return rootKeys, defsKeys
}

func assertValidDefsAndRefs(t *testing.T, doc map[string]any, rootID contract.TypeID, expectRootInDefs bool) {
	t.Helper()
	if doc["$schema"] != wantJSONSchemaDialect {
		t.Fatalf("$schema = %v, want %q", doc["$schema"], wantJSONSchemaDialect)
	}
	if doc["x-foundry-type-id"] != string(rootID) {
		t.Fatalf("x-foundry-type-id = %v, want %q", doc["x-foundry-type-id"], rootID)
	}
	defs, hasDefs := doc["$defs"].(map[string]any)
	if !hasDefs {
		if doc["$defs"] != nil {
			t.Fatalf("$defs has unexpected type %T", doc["$defs"])
		}
		defs = map[string]any{}
	} else if len(defs) == 0 {
		t.Fatal("empty $defs object should be omitted")
	}

	var checkRefs func(any)
	checkRefs = func(current any) {
		switch value := current.(type) {
		case map[string]any:
			for k, v := range value {
				if k == "$ref" {
					ref, ok := v.(string)
					if !ok || !strings.HasPrefix(ref, "#/$defs/") {
						t.Fatalf("non-local $ref: %v", v)
					}
					name := strings.TrimPrefix(ref, "#/$defs/")
					if _, exists := defs[name]; !exists {
						t.Fatalf("dangling $ref %q (not in $defs)", ref)
					}
				}
				if k == "discriminator" {
					if disc, ok := v.(map[string]any); ok {
						if mapping, ok := disc["mapping"].(map[string]any); ok {
							for tag, target := range mapping {
								ref, ok := target.(string)
								if !ok || !strings.HasPrefix(ref, "#/$defs/") {
									t.Fatalf("discriminator mapping %q has non-local ref %v", tag, target)
								}
								name := strings.TrimPrefix(ref, "#/$defs/")
								if _, exists := defs[name]; !exists {
									t.Fatalf("discriminator mapping %q has dangling ref %q", tag, ref)
								}
							}
						}
					}
				}
				checkRefs(v)
			}
		case []any:
			for _, item := range value {
				checkRefs(item)
			}
		}
	}
	checkRefs(doc)

	topWithoutDefs := maps.Clone(doc)
	delete(topWithoutDefs, "$defs")
	reachable := make(map[string]bool)
	queue := directDefRefs(topWithoutDefs)
	for len(queue) != 0 {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if reachable[name] {
			continue
		}
		reachable[name] = true
		queue = append(queue, directDefRefs(defs[name])...)
	}
	if len(reachable) != len(defs) {
		t.Fatalf("$defs has unreachable entries: reachable=%d defs=%d", len(reachable), len(defs))
	}
	for name := range defs {
		if !reachable[name] {
			t.Fatalf("$defs contains unreachable entry %q", name)
		}
	}
	rootInDefs := false
	for _, entry := range defs {
		if m, ok := entry.(map[string]any); ok && m["x-foundry-type-id"] == string(rootID) {
			rootInDefs = true
			break
		}
	}
	if rootInDefs != expectRootInDefs {
		t.Fatalf("root %q in $defs = %v, want %v", rootID, rootInDefs, expectRootInDefs)
	}
}

func TestJSONSchemaMatchesOpenAPICutForFixtureContracts(t *testing.T) {
	labelCat := englishCatalogue(t, "fields.amount", "help.amount")

	cases := []struct {
		name             string
		schema           contract.Schema
		catalog          *i18n.Catalog
		expectRootInDefs bool
		absentDefs       []string
	}{
		{
			name: "flat_object",
			schema: contract.Schema{Root: "example.Flat", Types: []contract.Type{
				{ID: "example.Flat", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "active", Type: "bool", Required: false},
					{Name: "count", Type: "int32", Required: true},
					{Name: "id", Type: "string", Required: true},
				}},
				{ID: "bool", Kind: contract.BooleanKind},
				{ID: "int32", Kind: contract.IntegerKind, Bits: 32, Signed: true},
				{ID: "string", Kind: contract.StringKind},
			}},
		},
		{
			name: "nested_objects",
			schema: contract.Schema{Root: "example.Order", Types: []contract.Type{
				{ID: "example.Order", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "customer", Type: "example.Customer", Required: true},
					{Name: "lines", Type: "example.Lines", Required: true},
					{Name: "meta", Type: "example.Meta", Required: false},
				}},
				{ID: "example.Customer", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "name", Type: "string", Required: true},
				}},
				{ID: "example.Lines", Kind: contract.ArrayKind, Element: "example.Line"},
				{ID: "example.Line", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "sku", Type: "string", Required: true},
					{Name: "qty", Type: "int64", Required: true},
				}},
				{ID: "example.Meta", Kind: contract.MapKind, Element: "string"},
				{ID: "int64", Kind: contract.IntegerKind, Bits: 64, Signed: true},
				{ID: "string", Kind: contract.StringKind},
			}},
		},
		{
			name: "tagged_union",
			schema: contract.Schema{Root: "example.PaymentMethod", Types: []contract.Type{
				{ID: "example.PaymentMethod", Kind: contract.UnionKind, Discriminator: "kind", Variants: []contract.Variant{
					{Tag: "bank", Type: "example.BankTransfer"},
					{Tag: "card", Type: "example.CardPayment"},
				}},
				{ID: "example.BankTransfer", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "iban", Type: "string", Required: true},
				}},
				{ID: "example.CardPayment", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "last4", Type: "string", Required: true},
					{Name: "exp_month", Type: "int32", Required: true},
				}},
				{ID: "int32", Kind: contract.IntegerKind, Bits: 32, Signed: true},
				{ID: "string", Kind: contract.StringKind},
			}},
			absentDefs: []string{"BankTransfer", "CardPayment", "PaymentMethod"},
		},
		{
			name: "recursive_alias_object",
			schema: contract.Schema{Root: "example.Node", Types: []contract.Type{
				{ID: "example.Node", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "next", Type: "example.NullableNode", Required: false},
					{Name: "value", Type: "string", Required: true},
				}},
				{ID: "example.NullableNode", Kind: contract.AliasKind, Element: "example.Node", Nullable: true},
				{ID: "string", Kind: contract.StringKind},
			}},
			expectRootInDefs: true,
		},
		{
			name: "recursive_slice_object",
			schema: contract.Schema{Root: "example.Tree", Types: []contract.Type{
				{ID: "example.Tree", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "children", Type: "example.TreeList", Required: false},
					{Name: "name", Type: "string", Required: true},
				}},
				{ID: "example.TreeList", Kind: contract.ArrayKind, Element: "example.Tree"},
				{ID: "string", Kind: contract.StringKind},
			}},
			expectRootInDefs: true,
		},
		{
			name: "recursive_tagged_union",
			schema: contract.Schema{Root: "example.Expr", Types: []contract.Type{
				{ID: "example.Expr", Kind: contract.UnionKind, Discriminator: "op", Variants: []contract.Variant{
					{Tag: "lit", Type: "example.LitExpr"},
					{Tag: "not", Type: "example.NotExpr"},
				}},
				{ID: "example.LitExpr", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "text", Type: "string", Required: true},
				}},
				{ID: "example.NotExpr", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "inner", Type: "example.Expr", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
			expectRootInDefs: true,
			absentDefs:       []string{"LitExpr", "NotExpr"},
		},
		{
			name: "enum",
			schema: contract.Schema{Root: "example.Status", Types: []contract.Type{
				{ID: "example.Status", Kind: contract.StringKind, Cases: []json.RawMessage{json.RawMessage(`"active"`), json.RawMessage(`"paused"`)}},
			}},
		},
		{
			name: "nullable_and_optional",
			schema: contract.Schema{Root: "example.Presence", Types: []contract.Type{
				{ID: "example.Presence", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "dynamic", Type: "example.Dynamic", Required: false},
					{Name: "optional_nonnull", Type: "string", Required: false},
					{Name: "optional_nullable", Type: "example.NullableString", Required: false},
					{Name: "quoted", Type: "example.QuotedInt64", Required: true},
					{Name: "required_nullable", Type: "example.NullableString", Required: true},
				}},
				{ID: "example.Dynamic", Kind: contract.DynamicKind},
				{ID: "example.NullableString", Kind: contract.AliasKind, Element: "string", Nullable: true},
				{ID: "example.QuotedInt64", Kind: contract.QuotedKind, Element: "int64"},
				{ID: "int64", Kind: contract.IntegerKind, Bits: 64, Signed: true},
				{ID: "string", Kind: contract.StringKind},
			}},
		},
		{
			name: "model_id_standalone",
			schema: contract.Schema{Root: "github.com/weiloon1234/Foundry-Go/model.ID[example.Order]", Types: []contract.Type{
				{ID: "github.com/weiloon1234/Foundry-Go/model.ID[example.Order]", Kind: contract.StringKind, Format: contract.UUIDFormat},
			}},
		},
		{
			name: "model_id_referenced",
			schema: contract.Schema{Root: "example.OrderRef", Types: []contract.Type{
				{ID: "example.OrderRef", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "order_id", Type: "github.com/weiloon1234/Foundry-Go/model.ID[example.Order]", Required: true},
				}},
				{ID: "github.com/weiloon1234/Foundry-Go/model.ID[example.Order]", Kind: contract.StringKind, Format: contract.UUIDFormat},
			}},
		},
		{
			name: "labelled_fields",
			schema: contract.Schema{Root: "example.Invoice", Types: []contract.Type{
				{ID: "example.Invoice", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "amount", Type: "example.Decimal", Required: true, Presentation: contract.Presentation{Kind: contract.MoneyPresentation, LabelKey: "fields.amount", HelpKey: "help.amount"}},
				}},
				{ID: "example.Decimal", Kind: contract.StringKind, Format: contract.DecimalFormat},
			}},
			catalog: labelCat,
		},
		{
			name: "map_with_typed_key_and_fixed_array",
			schema: contract.Schema{Root: "example.Index", Types: []contract.Type{
				{ID: "example.Index", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "owners", Type: "example.OwnerMap", Required: true},
					{Name: "pair", Type: "example.Pair", Required: true},
				}},
				{ID: "example.OwnerMap", Kind: contract.MapKind, Element: "string", Key: &contract.JSONKeyInfo{
					Syntax:  contract.ModelIDJSONKeySyntax,
					NonZero: true,
					Value:   contract.Type{ID: "github.com/weiloon1234/Foundry-Go/model.ID[example.User]", Kind: contract.StringKind, Format: contract.UUIDFormat},
				}},
				{ID: "example.Pair", Kind: contract.ArrayKind, Element: "string", Length: value.Set(2)},
				{ID: "string", Kind: contract.StringKind},
			}},
			absentDefs: []string{"UserID"},
		},
		{
			name: "root_alias_plain",
			schema: contract.Schema{Root: "example.RootAlias", Types: []contract.Type{
				{ID: "example.RootAlias", Kind: contract.AliasKind, Element: "example.Target"},
				{ID: "example.Target", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "name", Type: "string", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
		},
		{
			name: "root_alias_recursive",
			schema: contract.Schema{Root: "example.RecursiveAlias", Types: []contract.Type{
				{ID: "example.RecursiveAlias", Kind: contract.AliasKind, Element: "example.Link", Nullable: true},
				{ID: "example.Link", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "next", Type: "example.RecursiveAlias", Required: false},
					{Name: "value", Type: "string", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
			expectRootInDefs: true,
		},
		{
			name: "direct_self_recursive_object",
			schema: contract.Schema{Root: "example.DirectNode", Types: []contract.Type{
				{ID: "example.DirectNode", Kind: contract.ObjectKind, Nullable: true, Properties: []contract.Property{
					{Name: "parent", Type: "example.DirectNode", Required: false},
					{Name: "value", Type: "string", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
			expectRootInDefs: true,
		},
		{
			name: "same_unqualified_name_different_packages",
			schema: contract.Schema{Root: "example.Shipment", Types: []contract.Type{
				{ID: "example.Shipment", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "billed", Type: "example.com/billing.Item", Required: true},
					{Name: "shipped", Type: "example.com/shipping.Item", Required: true},
				}},
				{ID: "example.com/billing.Item", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "sku", Type: "string", Required: true},
				}},
				{ID: "example.com/shipping.Item", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "tracking", Type: "string", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
		},
		{
			name: "union_variant_name_collision",
			schema: contract.Schema{Root: "example.Envelope", Types: []contract.Type{
				{ID: "example.Envelope", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "event", Type: "example.Event", Required: true},
					{Name: "extra", Type: "example.Event_variant_0", Required: true},
				}},
				{ID: "example.Event", Kind: contract.UnionKind, Discriminator: "kind", Variants: []contract.Variant{
					{Tag: "created", Type: "example.CreatedPayload"},
				}},
				{ID: "example.CreatedPayload", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "id", Type: "string", Required: true},
				}},
				{ID: "example.Event_variant_0", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "note", Type: "string", Required: true},
				}},
				{ID: "string", Kind: contract.StringKind},
			}},
			absentDefs: []string{"CreatedPayload"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := openapi.JSONSchema(t.Context(), tc.schema, tc.catalog)
			if err != nil {
				t.Fatalf("JSONSchema failed: %v", err)
			}
			want := referenceCutJSONSchema(t, tc.schema, tc.catalog)

			gotDoc := decodeJSONObject(t, got)
			wantDoc := decodeJSONObject(t, want)
			if !reflect.DeepEqual(gotDoc, wantDoc) {
				t.Fatalf("parsed JSON mismatch:\ngot:\n%s\nwant:\n%s", got, want)
			}

			gotRootKeys, gotDefsKeys := objectKeyOrder(t, got)
			wantRootKeys, wantDefsKeys := objectKeyOrder(t, want)
			if !slices.Equal(gotRootKeys, wantRootKeys) {
				t.Fatalf("root key order = %v, want %v", gotRootKeys, wantRootKeys)
			}
			if !slices.Equal(gotDefsKeys, wantDefsKeys) {
				t.Fatalf("$defs key order = %v, want %v", gotDefsKeys, wantDefsKeys)
			}

			assertValidDefsAndRefs(t, gotDoc, tc.schema.Root, tc.expectRootInDefs)
			if defs, ok := gotDoc["$defs"].(map[string]any); ok {
				for _, absent := range tc.absentDefs {
					if _, exists := defs[absent]; exists {
						t.Fatalf("unexpected $defs entry %q", absent)
					}
				}
			}

			// Two calls return identical bytes; mutating caller's slice does not alias.
			snapshot := bytes.Clone(got)
			for i := range got {
				got[i] = 'X'
			}
			again, err := openapi.JSONSchema(t.Context(), tc.schema, tc.catalog)
			if err != nil {
				t.Fatalf("second JSONSchema call failed: %v", err)
			}
			if !bytes.Equal(snapshot, again) {
				t.Fatal("JSONSchema output is not deterministic or returned aliased bytes")
			}
		})
	}
}

func TestJSONSchemaPrunesUnreachableTypesAndNamesOwnTypesAlone(t *testing.T) {
	// Schema contains an unreachable extra type AND a type named "Issue" that
	// would collide with http.Issue inside a full client manifest.
	schema := contract.Schema{Root: "example.Report", Types: []contract.Type{
		{ID: "example.Report", Kind: contract.ObjectKind, Properties: []contract.Property{
			{Name: "issue", Type: "example.Issue", Required: true},
		}},
		{ID: "example.Issue", Kind: contract.ObjectKind, Properties: []contract.Property{
			{Name: "summary", Type: "string", Required: true},
		}},
		{ID: "example.Unused", Kind: contract.ObjectKind, Properties: []contract.Property{
			{Name: "secret", Type: "string", Required: true},
		}},
		{ID: "string", Kind: contract.StringKind},
	}}
	got, err := openapi.JSONSchema(t.Context(), schema, nil)
	if err != nil {
		t.Fatalf("JSONSchema failed: %v", err)
	}
	doc := decodeJSONObject(t, got)
	assertValidDefsAndRefs(t, doc, schema.Root, false)
	defs := doc["$defs"].(map[string]any)
	if _, exists := defs["Unused"]; exists {
		t.Fatal("unreachable schema type leaked into $defs")
	}
	if _, exists := defs["Issue"]; !exists {
		t.Fatalf("expected example.Issue to be named Issue using schema types alone; got $defs keys %v", slices.Collect(maps.Keys(defs)))
	}
}

func causeLabelCatalog(t *testing.T) *i18n.Catalog {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{
		{Key: "label.partial"},
		{Key: "label.complete"},
		{Key: "label.params", Parameters: []i18n.Parameter{{Name: "value", Kind: i18n.TextParameter}}},
	}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": {"label.partial": {Text: "Partial"}, "label.complete": {Text: "Complete"}, "label.params": {Text: "{{value}}"}},
		"ms": {"label.complete": {Text: "Lengkap"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestJSONSchemaLabelFindingsMatchManifest(t *testing.T) {
	catalog := causeLabelCatalog(t)
	labelled := func(props ...contract.Property) contract.Schema {
		return contract.Schema{Root: "example.Form", Types: []contract.Type{
			{ID: "example.Form", Kind: contract.ObjectKind, Properties: props},
			{ID: "string", Kind: contract.StringKind},
		}}
	}

	cases := []struct {
		name    string
		schema  contract.Schema
		catalog *i18n.Catalog
	}{
		{
			name:    "labels_without_catalog",
			schema:  labelled(contract.Property{Name: "a", Type: "string", Presentation: contract.Presentation{LabelKey: "label.complete", HelpKey: "label.partial"}}),
			catalog: nil,
		},
		{
			name:    "undeclared_key",
			schema:  labelled(contract.Property{Name: "unknown", Type: "string", Presentation: contract.Presentation{LabelKey: "label.unknown"}}),
			catalog: catalog,
		},
		{
			name:    "parameterized_key",
			schema:  labelled(contract.Property{Name: "params", Type: "string", Presentation: contract.Presentation{LabelKey: "label.params"}}),
			catalog: catalog,
		},
		{
			name:    "missing_locale_template",
			schema:  labelled(contract.Property{Name: "partial", Type: "string", Presentation: contract.Presentation{LabelKey: "label.partial"}}),
			catalog: catalog,
		},
		{
			name: "all_causes_combined",
			schema: labelled(
				contract.Property{Name: "unknown", Type: "string", Presentation: contract.Presentation{LabelKey: "label.unknown"}},
				contract.Property{Name: "params", Type: "string", Presentation: contract.Presentation{LabelKey: "label.params"}},
				contract.Property{Name: "partial", Type: "string", Presentation: contract.Presentation{LabelKey: "label.partial", HelpKey: "label.partial"}},
				contract.Property{Name: "complete", Type: "string", Presentation: contract.Presentation{LabelKey: "label.complete"}},
			),
			catalog: catalog,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotBytes, gotErr := openapi.JSONSchema(t.Context(), tc.schema, tc.catalog)
			if gotBytes != nil || gotErr == nil {
				t.Fatalf("expected label refusal, got bytes=%d err=%v", len(gotBytes), gotErr)
			}
			_, wantErr := manifest.Build(t.Context(), manifest.Sources{Schemas: []contract.Schema{tc.schema}, Catalog: tc.catalog})
			if wantErr == nil {
				t.Fatal("manifest.Build unexpectedly accepted invalid labels")
			}
			gotFindings, gotOther := diagnostic.Findings(gotErr)
			wantFindings, wantOther := diagnostic.Findings(wantErr)
			if len(gotOther) != 0 || len(wantOther) != 0 {
				t.Fatalf("non-finding errors: got=%v want=%v", gotOther, wantOther)
			}
			if len(gotFindings) == 0 || len(gotFindings) != len(wantFindings) {
				t.Fatalf("findings count mismatch: got=%v want=%v", gotFindings, wantFindings)
			}
			for i := range wantFindings {
				if gotFindings[i].String() != wantFindings[i].String() {
					t.Errorf("finding %d:\ngot:  %s\nwant: %s", i, gotFindings[i].String(), wantFindings[i].String())
				}
			}
		})
	}

	t.Run("no_labels_accepts_nil_catalog", func(t *testing.T) {
		schema := labelled(contract.Property{Name: "plain", Type: "string", Required: true})
		if _, err := openapi.JSONSchema(t.Context(), schema, nil); err != nil {
			t.Fatalf("label-free schema rejected nil catalog: %v", err)
		}
	})

	t.Run("zero_catalog_rejected", func(t *testing.T) {
		schema := labelled(contract.Property{Name: "plain", Type: "string", Required: true})
		if _, err := openapi.JSONSchema(t.Context(), schema, &i18n.Catalog{}); err == nil {
			t.Fatal("invalid zero *i18n.Catalog was accepted")
		}
	})
}

func makeSizedCatalog(t testing.TB, extraMessages int) *i18n.Catalog {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	definitions := make([]i18n.MessageDefinition, 0, 2+extraMessages)
	en := make(map[i18n.MessageKey]i18n.Template, 2+extraMessages)
	ms := make(map[i18n.MessageKey]i18n.Template, 2+extraMessages)

	add := func(key i18n.MessageKey, enText, msText string) {
		definitions = append(definitions, i18n.MessageDefinition{Key: key})
		en[key] = i18n.Template{Text: enText}
		ms[key] = i18n.Template{Text: msText}
	}
	add("fields.amount", "Amount", "Jumlah")
	add("help.amount", "Total amount", "Jumlah keseluruhan")
	for i := range extraMessages {
		key := i18n.MessageKey(fmt.Sprintf("unrelated.group_%02d.msg_%04d", i%32, i))
		add(key, fmt.Sprintf("Unrelated message %d", i), fmt.Sprintf("Mesej tidak berkaitan %d", i))
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, definitions, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": en,
		"ms": ms,
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func labelledBenchmarkSchema() contract.Schema {
	return contract.Schema{Root: "example.ToolInput", Types: []contract.Type{
		{ID: "example.ToolInput", Kind: contract.ObjectKind, Properties: []contract.Property{
			{Name: "amount", Type: "example.Decimal", Required: true, Presentation: contract.Presentation{Kind: contract.MoneyPresentation, LabelKey: "fields.amount", HelpKey: "help.amount"}},
			{Name: "note", Type: "string", Required: false},
		}},
		{ID: "example.Decimal", Kind: contract.StringKind, Format: contract.DecimalFormat},
		{ID: "string", Kind: contract.StringKind},
	}}
}

func TestJSONSchemaCostIndependentOfUnrelatedCatalogMessages(t *testing.T) {
	schema := labelledBenchmarkSchema()
	small := makeSizedCatalog(t, 0)
	large := makeSizedCatalog(t, 4000)

	smallOut, err := openapi.JSONSchema(t.Context(), schema, small)
	if err != nil {
		t.Fatal(err)
	}
	largeOut, err := openapi.JSONSchema(t.Context(), schema, large)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(smallOut, largeOut) {
		t.Fatal("unrelated catalog messages changed JSONSchema output")
	}

	ctx := t.Context()
	smallAllocs := testing.AllocsPerRun(50, func() {
		if _, err := openapi.JSONSchema(ctx, schema, small); err != nil {
			t.Fatal(err)
		}
	})
	largeAllocs := testing.AllocsPerRun(50, func() {
		if _, err := openapi.JSONSchema(ctx, schema, large); err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("JSONSchema allocs/run: small(2 msgs)=%.0f, large(4002 msgs)=%.0f", smallAllocs, largeAllocs)
	// The race detector and the runtime add a few allocations of their own between
	// runs; copying the catalogue would add at least one per unrelated message.
	const noise = 32
	if largeAllocs > smallAllocs+noise {
		t.Fatalf("allocations grew with unrelated catalog messages: small=%.0f large=%.0f", smallAllocs, largeAllocs)
	}
}

func BenchmarkJSONSchemaSmallCatalog(b *testing.B) {
	schema := labelledBenchmarkSchema()
	catalog := makeSizedCatalog(b, 0)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := openapi.JSONSchema(ctx, schema, catalog); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkJSONSchemaLargeCatalog(b *testing.B) {
	schema := labelledBenchmarkSchema()
	catalog := makeSizedCatalog(b, 4000)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := openapi.JSONSchema(ctx, schema, catalog); err != nil {
			b.Fatal(err)
		}
	}
}

func TestJSONSchemaRefusesInvalidSchemasWithLocatedMessages(t *testing.T) {
	cases := []struct {
		name     string
		ctx      context.Context
		schema   contract.Schema
		wantText []string
		wantErr  error
	}{
		{
			name:     "empty_root",
			ctx:      t.Context(),
			schema:   contract.Schema{Root: "", Types: []contract.Type{{ID: "string", Kind: contract.StringKind}}},
			wantText: []string{"root", "empty"},
			wantErr:  fault.Invalid,
		},
		{
			name:     "missing_root_empty_types",
			ctx:      t.Context(),
			schema:   contract.Schema{Root: "example.Missing"},
			wantText: []string{"example.Missing", "missing"},
			wantErr:  fault.Invalid,
		},
		{
			name: "missing_root_nonempty_types",
			ctx:  t.Context(),
			schema: contract.Schema{Root: "example.Missing", Types: []contract.Type{
				{ID: "example.Other", Kind: contract.StringKind},
			}},
			wantText: []string{"example.Missing", "missing"},
			wantErr:  fault.Invalid,
		},
		{
			name: "dangling_property_type",
			ctx:  t.Context(),
			schema: contract.Schema{Root: "example.Broken", Types: []contract.Type{
				{ID: "example.Broken", Kind: contract.ObjectKind, Properties: []contract.Property{
					{Name: "x", Type: "example.DoesNotExist", Required: true},
				}},
			}},
			wantText: []string{"example.Broken"},
			wantErr:  fault.Invalid,
		},
		{
			name:     "control_char_root",
			ctx:      t.Context(),
			schema:   contract.Schema{Root: "example.\nBad", Types: []contract.Type{{ID: "string", Kind: contract.StringKind}}},
			wantText: []string{"root"},
			wantErr:  fault.Invalid,
		},
		{
			name:     "nil_context",
			ctx:      nil,
			schema:   contract.Schema{Root: "string", Types: []contract.Type{{ID: "string", Kind: contract.StringKind}}},
			wantText: []string{"context"},
			wantErr:  fault.Invalid,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := openapi.JSONSchema(tc.ctx, tc.schema, nil)
			if out != nil || err == nil {
				t.Fatalf("expected error, got bytes=%d err=%v", len(out), err)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			msg := err.Error()
			for _, fragment := range tc.wantText {
				if !strings.Contains(msg, fragment) {
					t.Errorf("error %q does not contain %q", msg, fragment)
				}
			}
		})
	}

	t.Run("cancelled_context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		schema := contract.Schema{Root: "string", Types: []contract.Type{{ID: "string", Kind: contract.StringKind}}}
		if _, err := openapi.JSONSchema(ctx, schema, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context returned %v, want context.Canceled", err)
		}
	})
}
