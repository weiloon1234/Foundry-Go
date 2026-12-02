package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type ManifestFailure struct {
	Reason h.ErrorCode `json:"reason"`
}

func strictManifestRoute(t *testing.T, name string, target h.ErrorDeclaration) h.RouteRegistration {
	t.Helper()
	typ := reflect.TypeFor[ManifestFailure]()
	schema, err := contractmeta.Struct(typ, []reflect.Type{typ}, nil)
	if err != nil {
		t.Fatal(err)
	}
	shape := h.DefineErrorShape(contract.DefineJSON[ManifestFailure](schema))
	var rows []h.FailureMapping
	for _, d := range h.ErrorDefinitions() {
		rows = append(rows, h.MapFailures(target, d.Code))
	}
	for _, code := range []idempotency.Code{idempotency.BadKey, idempotency.Mismatch, idempotency.Capacity, idempotency.InProgress, idempotency.Unavailable} {
		rows = append(rows, h.MapFailures(h.IdempotencySource(code), h.IdempotencySource(code)))
	}
	scope := h.DefineScope("/"+name, h.RouteID(name)).WithErrorPolicy(h.DefineErrorPolicy(shape, rows...)).WithNoStore()
	route := h.DefineRoute(h.RouteSpec{ID: "read", Method: h.GET, Access: h.Public}, h.StaticPath("/read"))
	return h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204), h.Within(scope),
		h.Errors(h.DefineError("busy", 409, "Busy."))).Handle(
		func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
			t.Error("manifest build called a handler")
			return h.NoContent{}, nil
		})
}

// v14Operation matches the operation accepted by the reader before strict
// presentation. All other fields use the same v14 document declarations.
type v14Operation struct {
	TableOperation    *contract.TableOperationBinding `json:"table_operation,omitempty"`
	Route             h.RouteInfo                     `json:"route"`
	Name              string                          `json:"name"`
	Path              []Parameter                     `json:"path"`
	Query             []Parameter                     `json:"query"`
	Headers           []Parameter                     `json:"headers"`
	Body              *Payload                        `json:"body,omitempty"`
	Response          *Payload                        `json:"response,omitempty"`
	Status            int                             `json:"status"`
	Statuses          []int                           `json:"statuses,omitempty"`
	Redirect          bool                            `json:"redirect,omitempty"`
	FileTransferBytes int64                           `json:"file_transfer_bytes,omitempty"`
	Limits            h.EndpointLimits                `json:"limits"`
	Idempotency       *h.IdempotencyInfo              `json:"idempotency,omitempty"`
	Preparation       bool                            `json:"preparation,omitempty"`
	Validation        *validation.Description         `json:"validation,omitempty"`
	Errors            []h.ErrorCode                   `json:"errors,omitempty"`
	RefreshCookie     *h.RefreshCookieInfo            `json:"refresh_cookie,omitempty"`
}

func readPrePolicyV14(data []byte) error {
	var doc struct {
		Document
		HTTP []v14Operation `json:"http"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return err
	}
	if doc.Version != 14 {
		return invalid("unsupported manifest version")
	}
	return nil
}

func TestStrictErrorManifestReadersAndProjection(t *testing.T) {
	target := h.DefineError("try_again", 429, "Try again.")
	second := h.DefineError("try_later", 503, "Try later.")
	ordinary := errorDetailsRoute(t, "ordinary", h.GET)
	defaultSource := errorDetailsManifest(t, ordinary)
	defaultBytes, _ := defaultSource.JSON()
	if err := readPrePolicyV14(defaultBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(defaultBytes); err != nil {
		t.Fatal(err)
	}
	full := errorDetailsManifest(t, ordinary, strictManifestRoute(t, "first", target), strictManifestRoute(t, "second", second))
	raw, _ := full.JSON()
	if err := readPrePolicyV14(raw); err == nil || !strings.Contains(err.Error(), `unknown field "error_presentation"`) {
		t.Fatal("pre-policy reader accepted the strict extension", err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := decoded.JSON()
	if !bytes.Equal(raw, again) {
		t.Fatal("strict manifest changed across Decode")
	}
	for _, tc := range []struct {
		route h.RouteID
		code  h.ErrorCode
		other h.ErrorCode
	}{{"first", "try_again", "try_later"}, {"second", "try_later", "try_again"}, {"ordinary", "", ""}} {
		t.Run(string(tc.route), func(t *testing.T) {
			view, err := decoded.Project(Selection{Routes: []h.RouteID{tc.route}})
			if err != nil {
				t.Fatal(err)
			}
			doc, _ := view.Snapshot()
			op := doc.HTTP[0]
			if tc.code == "" {
				projected, _ := view.JSON()
				if !bytes.Equal(projected, defaultBytes) {
					t.Fatal("ordinary projection differs from default-only manifest")
				}
				return
			}
			p, v := op.ErrorPresentation, op.ErrorVariants
			if p == nil || v == nil || !p.NoStore || !v.NoStore || p.Shape != v.Shape || v.Field != "reason" ||
				len(p.Map) != len(h.ErrorDefinitions()) || p.Map[h.InternalError] != tc.code {
				t.Fatal("projection lost the operation's shape or mapping")
			}
			target, foreign := false, false
			for _, d := range doc.Errors {
				target = target || d.Code == tc.code
				foreign = foreign || d.Code == tc.other
			}
			if !target || foreign || slices.Contains(op.Errors, tc.code) || !slices.Contains(op.Errors, "busy") {
				t.Fatal("projection changed direct references or mapping-only reachability")
			}
			index := slices.IndexFunc(v.Variants, func(v h.ErrorVariant) bool { return v.Status == 503 && v.Code == tc.code })
			if index < 0 || len(v.Variants[index].Producers) < 2 {
				t.Fatal("503 lost source status or producer distinctions")
			}
			delete(p.Map, h.InternalError)
			v.Variants[index].Producers[0] = h.ErrorProducer{}
			v.Variants[index].Status = 200
			fresh, _ := view.Snapshot()
			restored := fresh.HTTP[0]
			if restored.ErrorPresentation.Map[h.InternalError] != tc.code || restored.ErrorVariants.Variants[index].Status != 503 ||
				reflect.DeepEqual(v.Variants[index].Producers[0], restored.ErrorVariants.Variants[index].Producers[0]) {
				t.Fatal("snapshot mutation reached frozen manifest")
			}
		})
	}
}

func TestMalformedStrictErrorManifest(t *testing.T) {
	full := errorDetailsManifest(t, strictManifestRoute(t, "strict", h.DefineError("try_again", 429, "Try again.")))
	for _, tc := range []struct {
		name string
		edit func(*Document, *Operation)
	}{
		{"missing source", func(_ *Document, op *Operation) { delete(op.ErrorPresentation.Map, h.BadRequest) }},
		{"foreign source", func(_ *Document, op *Operation) { op.ErrorPresentation.Map["foreign"] = h.InternalError }},
		{"missing target", func(_ *Document, op *Operation) { op.ErrorPresentation.Map[h.BadRequest] = "unknown" }},
		{"missing reference", func(_ *Document, op *Operation) {
			op.Errors = slices.DeleteFunc(op.Errors, func(c h.ErrorCode) bool { return c == h.BadRequest })
		}},
		{"duplicate reference", func(_ *Document, op *Operation) { op.Errors = append(op.Errors, "busy") }},
		{"missing shape", func(_ *Document, op *Operation) { op.ErrorPresentation.Shape = "missing" }},
		{"wrong shape", func(d *Document, op *Operation) { op.ErrorPresentation.Shape = d.ErrorType }},
		{"optional field", func(d *Document, op *Operation) {
			for i := range d.Types {
				if d.Types[i].ID == op.ErrorPresentation.Shape {
					d.Types[i].Properties[0].Required = false
				}
			}
		}},
		{"insufficient budget", func(_ *Document, op *Operation) { op.Limits.Response.Bytes = 1 }},
		{"reserved direct", func(d *Document, op *Operation) {
			d.Errors = append(d.Errors, h.ErrorDefinition{Code: h.ErrorCode(idempotency.InProgress), Status: 409, Message: "Foreign."})
			op.Errors = append(op.Errors, h.ErrorCode(idempotency.InProgress))
		}},
		{"detailed target", func(d *Document, op *Operation) {
			for i := range d.Errors {
				if d.Errors[i].Code == "try_again" {
					d.Errors[i].DetailsType = op.ErrorPresentation.Shape
				}
			}
		}},
		{"detailed direct", func(d *Document, op *Operation) {
			for i := range d.Errors {
				if d.Errors[i].Code == "busy" {
					d.Errors[i].DetailsType = op.ErrorPresentation.Shape
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, _ := full.Snapshot()
			tc.edit(&doc, &doc.HTTP[0])
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Decode(data); err == nil {
				t.Fatal("accepted malformed strict manifest")
			}
		})
	}
	raw, _ := full.JSON()
	for _, replacement := range []string{`"no_store":null`, `"no_store":true,"no_store":false`, `"NO_STORE":false`} {
		data := bytes.Replace(raw, []byte(`"no_store": true`), []byte(replacement), 1)
		if bytes.Equal(data, raw) {
			t.Fatal("strict no_store missing")
		}
		if _, err := Decode(data); err == nil {
			t.Fatal("accepted malformed extension member", replacement)
		}
	}
	data := bytes.Replace(raw, []byte(`"bad_request": "try_again"`), []byte(`"bad_request":"try_again","bad_request":"try_again"`), 1)
	if bytes.Equal(data, raw) {
		t.Fatal("strict mapping missing")
	}
	if _, err := Decode(data); err == nil {
		t.Fatal("accepted a duplicate mapped source")
	}
}

func TestStrictManifestIdempotencySources(t *testing.T) {
	base := errorDetailsManifest(t, strictManifestRoute(t, "strict", h.DefineError("try_again", 429, "Try again.")))
	doc, _ := base.Snapshot()
	op := &doc.HTTP[0]
	op.Route.Method = h.POST
	op.Idempotency = &h.IdempotencyInfo{
		Operation: "submit", Version: 1, Header: h.IdempotencyKeyHeader,
		MinKeyBytes: idempotency.MinKeyBytes, MaxKeyBytes: idempotency.MaxKeyBytes,
		KeyPattern: idempotency.KeyPattern(idempotency.MaxKeyBytes), Fingerprint: "prepared-path-query-body-v1",
		SuccessOnly: true, DuplicateWaitMilliseconds: 100, RetentionSeconds: 3600,
	}
	for _, d := range []h.ErrorDeclaration{h.IdempotencyBadKey, h.IdempotencyMismatch, h.IdempotencyInProgress, h.IdempotencyCapacity, h.IdempotencyUnavailable} {
		def, err := d.Description()
		if err != nil {
			t.Fatal(err)
		}
		doc.Errors = append(doc.Errors, def)
		op.Errors = append(op.Errors, def.Code)
		op.ErrorPresentation.Map[def.Code] = def.Code
	}
	encode := func() []byte {
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	source, err := Decode(encode())
	if err != nil {
		t.Fatal(err)
	}
	decoded, _ := source.Snapshot()
	strict := decoded.HTTP[0]
	if len(strict.ErrorPresentation.Map) != 22 || !slices.ContainsFunc(strict.ErrorVariants.Variants, func(v h.ErrorVariant) bool {
		return v.Status == 409 && v.Code == h.ErrorCode(idempotency.InProgress)
	}) {
		t.Fatal("strict idempotent operation lost applicable source mappings")
	}
	code := h.ErrorCode(idempotency.InProgress)
	delete(op.ErrorPresentation.Map, code)
	if _, err := Decode(encode()); err == nil {
		t.Fatal("accepted incomplete idempotency mappings")
	}
	op.ErrorPresentation.Map[code] = code
	op.Errors = slices.DeleteFunc(op.Errors, func(c h.ErrorCode) bool { return c == code })
	if _, err := Decode(encode()); err == nil {
		t.Fatal("accepted absent idempotency source reference")
	}
	op.Errors = append(op.Errors, code)
	for i := range doc.Errors {
		if doc.Errors[i].Code == code {
			doc.Errors[i].Status = 429
		}
	}
	if _, err := Decode(encode()); err == nil {
		t.Fatal("accepted a contradictory canonical idempotency definition")
	}
}
