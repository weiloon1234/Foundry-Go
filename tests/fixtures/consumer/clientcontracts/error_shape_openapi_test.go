package clientcontracts

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/openapi"
)

// A reader must also describe an idempotent operation from its serialized
// document, without opening a store or possessing the server's Go types.
func TestStrictOpenAPIStatusAndRetryProducers(t *testing.T) {
	_, source := ErrorShapeClientFixture(t)
	doc, err := source.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(doc.HTTP, func(op manifest.Operation) bool { return op.Route.ID == "service.probe" })
	op := &doc.HTTP[i]
	op.Idempotency = &h.IdempotencyInfo{Operation: "service.probe", Version: 1, Header: h.IdempotencyKeyHeader, MinKeyBytes: idempotency.MinKeyBytes, MaxKeyBytes: idempotency.MaxKeyBytes, KeyPattern: idempotency.KeyPattern(idempotency.MaxKeyBytes), Fingerprint: "prepared-path-query-body-v1", SuccessOnly: true, DuplicateWaitMilliseconds: 1000, RetentionSeconds: 3600}
	for _, d := range []h.ErrorDeclaration{h.IdempotencyBadKey, h.IdempotencyMismatch, h.IdempotencyInProgress, h.IdempotencyCapacity, h.IdempotencyUnavailable} {
		def, err := d.Description()
		if err != nil {
			t.Fatal(err)
		}
		doc.Errors = append(doc.Errors, def)
		op.Errors = append(op.Errors, def.Code)
		op.ErrorPresentation.Map[def.Code] = "temporarily_unavailable"
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	source, err = manifest.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = openapi.Render(source, openapi.Options{Title: "Service", APIVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	get := func(keys ...string) map[string]any {
		o := document
		for _, key := range keys {
			var ok bool
			o, ok = o[key].(map[string]any)
			if !ok {
				t.Fatalf("missing object %v", keys)
			}
		}
		return o
	}
	response := func(status string, keys ...string) map[string]any {
		return get(append([]string{"paths", "/service/probe", "post", "responses", status}, keys...)...)
	}
	hints := response("503", "headers", "Retry-After")
	if hints["required"] == true || hints["schema"].(map[string]any)["maximum"] != float64(86400) {
		t.Fatal(hints)
	}
	if response("429", "headers", "Retry-After", "schema")["maximum"] != nil {
		t.Fatal("unbounded rate hint truncated")
	}
	response("429", "headers", "X-RateLimit-Limit")
	for _, status := range []string{"204", "400", "409", "429", "500", "503"} {
		if response(status, "headers", "Cache-Control", "schema")["const"] != "no-store" {
			t.Fatal(status)
		}
	}
	for _, status := range []string{"429", "500", "503"} {
		schema := response(status, "content", "application/json", "schema")
		if schema["$ref"] == nil {
			t.Fatal("missing closed shape reference")
		}
		enums := response(status, "content", "application/json", "schema", "properties", "code")["enum"].([]any)
		if len(enums) != 1 || enums[0] != "temporarily_unavailable" {
			t.Fatal(status, enums)
		}
	}
	if get("paths", "/service/head", "head", "responses", "503")["content"] != nil {
		t.Fatal("HEAD error has content")
	}
	get("paths", "/queues/probe", "get", "responses", "409", "content", "application/json", "schema", "properties", "reason")
}
