package manifest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

type NonEmptyManifestSKU string

func (s NonEmptyManifestSKU) MarshalJSON() ([]byte, error) { return json.Marshal(string(s)) }
func (s *NonEmptyManifestSKU) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	*s = NonEmptyManifestSKU(text)
	return nil
}
func (NonEmptyManifestSKU) JSONContract() contract.JSON[NonEmptyManifestSKU] {
	typ := reflect.TypeFor[NonEmptyManifestSKU]()
	id := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	return contract.DefineJSONValue[NonEmptyManifestSKU](contract.Schema{
		Root:  id,
		Types: []contract.Type{{ID: id, Kind: contract.StringKind, NonEmpty: true}},
	})
}

type NonEmptyManifestBody struct {
	SKU  NonEmptyManifestSKU `json:"sku"`
	Note string              `json:"note"`
}

func nonEmptyManifestBodyJSON() contract.JSON[NonEmptyManifestBody] {
	skuType := reflect.TypeFor[NonEmptyManifestSKU]()
	skuID := contract.TypeID(skuType.PkgPath() + "." + skuType.Name())
	bodyType := reflect.TypeFor[NonEmptyManifestBody]()
	bodyID := contract.TypeID(bodyType.PkgPath() + "." + bodyType.Name())
	return contract.DefineJSON[NonEmptyManifestBody](contract.Schema{
		Root: bodyID,
		Types: []contract.Type{
			{ID: bodyID, Kind: contract.ObjectKind, Properties: []contract.Property{
				{Name: "sku", Type: skuID, Required: true},
				{Name: "note", Type: "string", Required: true},
			}},
			contract.JSONType(skuID, (NonEmptyManifestSKU("")).JSONContract),
			{ID: "string", Kind: contract.StringKind},
		},
	})
}

// TestNonEmptyManifestRoundTripAndUnknownFields checks that non_empty is
// written, survives Decode canonically, and that Decode refuses a future version
// and unknown fields.
func TestNonEmptyManifestRoundTripAndUnknownFields(t *testing.T) {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "items.store", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/items"))
	ep := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.JSONBody(nonEmptyManifestBodyJSON()), foundryhttp.EmptyResponse(204))
	router, err := foundryhttp.NewRouter(ep.Handle(func(context.Context, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, NonEmptyManifestBody]) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{HTTP: router})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := source.JSON()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Version != manifest.Version {
		t.Fatalf("manifest version = %d, want %d", doc.Version, manifest.Version)
	}
	if !bytes.Contains(raw, []byte(`"non_empty": true`)) {
		t.Fatalf("manifest missing non_empty on SKU type:\n%s", raw)
	}

	// The current reader accepts manifest.Version and round-trips canonically.
	roundTrip, err := manifest.Decode(raw)
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	again, err := roundTrip.JSON()
	if err != nil || !bytes.Equal(raw, again) {
		t.Fatalf("round-trip drifted: %v", err)
	}

	// The current reader rejects a future version and unknown fields.
	currentVersion := []byte(fmt.Sprintf(`"version": %d`, manifest.Version))
	future := bytes.Replace(raw, currentVersion, []byte(fmt.Sprintf(`"version": %d`, manifest.Version+1)), 1)
	if _, err := manifest.Decode(future); err == nil {
		t.Fatal("reader accepted future version document")
	}
	unknownField := bytes.Replace(raw, []byte(`"non_empty": true`), []byte(`"non_empty": true, "future_flag": true`), 1)
	if _, err := manifest.Decode(unknownField); err == nil {
		t.Fatal("reader accepted unknown field")
	}
}
