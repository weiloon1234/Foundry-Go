package manifest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/httpheader"
	"github.com/weiloon1234/Foundry-Go/internal/httppath"
	"github.com/weiloon1234/Foundry-Go/internal/httpquery"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/validation"
)

type typeIndex map[contract.TypeID]contract.Type

func (types typeIndex) has(id contract.TypeID) bool { _, ok := types[id]; return id != "" && ok }

func normalizeHTTP(d *Document, types typeIndex) error {
	passwords := types.passwordTypes()
	if d.HTTP == nil {
		d.HTTP = []Operation{}
	}
	if len(d.HTTP)+len(d.RawRoutes) > MaxOperations || len(d.Errors) > MaxOperations {
		return invalid("HTTP catalogue is too large")
	}
	builtins := make(map[foundryhttp.ErrorCode]foundryhttp.ErrorDefinition)
	for _, definition := range foundryhttp.ErrorDefinitions() {
		builtins[definition.Code] = definition
	}
	errors := make(map[foundryhttp.ErrorCode]foundryhttp.ErrorDefinition)
	for _, definition := range d.Errors {
		if _, exists := errors[definition.Code]; exists {
			return invalid("duplicate error code")
		}
		errors[definition.Code] = definition
		if builtin, found := builtins[definition.Code]; found {
			if builtin != definition {
				return invalid("builtin error definition changed")
			}
		} else if err := foundryhttp.DefineError(definition.Code, definition.Status, definition.Message).Validate(); err != nil {
			return err
		}
		if definition.DetailsType != "" {
			if !types.has(definition.DetailsType) {
				return invalid("missing error details type")
			}
			if definition.DetailsType == d.ErrorType {
				return invalid("HTTP error details cannot use the error envelope")
			}
			if err := contract.RequireObjectRoot(contract.Schema{Root: definition.DetailsType, Types: []contract.Type{types[definition.DetailsType]}}); err != nil {
				return err
			}
			if definition.Status == 401 {
				return invalid("HTTP error details cannot use status 401")
			}
		}
	}
	for code := range builtins {
		if _, exists := errors[code]; !exists {
			return invalid("builtin error definition is missing")
		}
	}
	slices.SortFunc(d.Errors, func(a, b foundryhttp.ErrorDefinition) int { return cmp.Compare(a.Code, b.Code) })
	expectedError, err := foundryhttp.ErrorResponseJSON().Description()
	if err != nil {
		return err
	}
	if d.ErrorType != expectedError.Root {
		return invalid("HTTP error envelope identity changed")
	}
	for _, expected := range expectedError.Types {
		if !reflect.DeepEqual(types[expected.ID], expected) {
			return invalid("HTTP error envelope shape changed")
		}
	}
	ids, names := make(map[foundryhttp.RouteID]bool), make(map[string]bool)
	for _, route := range d.RawRoutes {
		if !route.Raw || ids[route.ID] {
			return invalid("invalid or duplicate raw route")
		}
		if err := validateRoute(route); err != nil {
			return err
		}
		ids[route.ID] = true
	}
	for index := range d.HTTP {
		op := &d.HTTP[index]
		if op.Path == nil {
			op.Path = []Parameter{}
		}
		if op.Query == nil {
			op.Query = []Parameter{}
		}
		if op.Headers == nil {
			op.Headers = []Parameter{}
		}
		if err := validateRoute(op.Route); err != nil {
			return err
		}
		name, err := clientName(string(op.Route.ID))
		if err != nil {
			return err
		}
		if op.Route.Raw || ids[op.Route.ID] || names[name] || op.Name != name {
			return invalid("duplicate route or conflicting client name")
		}
		ids[op.Route.ID], names[name] = true, true
		if op.Limits.Validate() != nil {
			return invalid("invalid endpoint status or limits")
		}
		if err := operationStatus(op); err != nil {
			return err
		}
		if op.Route.Method == foundryhttp.TRACE || (op.Route.Method == foundryhttp.GET || op.Route.Method == foundryhttp.HEAD) && op.Body != nil {
			return invalid("typed endpoint method disagrees with its payload")
		}
		segments, _ := httppath.Parse(op.Route.Path)
		pathIndex := 0
		for _, segment := range segments {
			if segment.Name == "" {
				continue
			}
			if pathIndex >= len(op.Path) {
				return invalid("missing path parameter")
			}
			p := op.Path[pathIndex]
			if p.Name != segment.Name || p.CatchAll != segment.Tail || !p.Required || p.Repeated || p.DefaultURL.IsSet() {
				return invalid("path parameter disagrees with route pattern")
			}
			if err := types.urlParameter(p); err != nil {
				return err
			}
			pathIndex++
		}
		if pathIndex != len(op.Path) {
			return invalid("unused path parameter")
		}
		seen := make(map[string]bool)
		for _, p := range op.Query {
			if seen[p.Name] || p.CatchAll || !httpquery.ValidName(p.Name) {
				return invalid("invalid or duplicate query parameter")
			}
			seen[p.Name] = true
			if err := types.urlParameter(p); err != nil {
				return err
			}
		}
		if len(op.Headers) > 0 {
			if err := op.Limits.Headers.Validate(); err != nil {
				return err
			}
			if len(op.Headers) > op.Limits.Headers.Fields {
				return invalid("request header declarations exceed field limit")
			}
		}
		headerNames := make(map[string]bool, len(op.Headers))
		remaining := op.Limits.Headers.Bytes
		for i := range op.Headers {
			p := &op.Headers[i]
			name, err := httpheader.CanonicalName(p.Name)
			if err != nil || httpheader.ReservedRequestName(name) || headerNames[name] || p.Repeated || p.CatchAll || p.DefaultURL.IsSet() {
				return invalid("invalid, reserved or duplicate request header")
			}
			p.Name = name
			headerNames[name] = true
			if len(name) > remaining {
				return invalid("request header declarations exceed byte limit")
			}
			remaining -= len(name)
			if err := types.parameter(*p); err != nil {
				return err
			}
		}
		slices.SortFunc(op.Headers, func(a, b Parameter) int { return cmp.Compare(a.Name, b.Name) })
		if op.Body != nil && op.Body.MediaType == "application/x-www-form-urlencoded" {
			if err := op.Limits.Form.Validate(); err != nil {
				return err
			}
		}
		if op.Body != nil && op.Body.Raw != nil {
			if err := op.Limits.Raw.Validate(); err != nil {
				return err
			}
		}
		if err := types.payload(op.Body, true); err != nil {
			return err
		}
		if err := types.payload(op.Response, false); err != nil {
			return err
		}
		var transferBytes int64
		if op.Response != nil && op.Response.File != nil {
			transferBytes, err = op.Response.File.TransferBytes(op.Limits.Files)
			if err != nil {
				return err
			}
		}
		if op.FileTransferBytes != transferBytes {
			return invalid("file transfer bound disagrees with its declared limits")
		}
		if op.Response != nil && (op.Status == 204 || op.Status == 205) {
			return invalid("bodyless response status has a payload")
		}
		if op.Validation != nil {
			rule, err := op.Validation.Normalize()
			if err != nil {
				return err
			}
			op.Validation = &rule
		}
		if op.Body != nil && op.Body.MediaType == "multipart/form-data" {
			for i := range op.Body.Parts {
				part := &op.Body.Parts[i]
				if part.Kind == foundryhttp.MultipartFile {
					if op.Validation != nil {
						part.ContentTypes, part.Extensions, part.MaxBytes = extractFileConstraints(op.Validation, part.Name, op.Limits.Multipart)
					} else if part.MaxBytes == 0 && op.Limits.Multipart.FileBytes > 0 {
						part.MaxBytes = op.Limits.Multipart.FileBytes
					}
				}
			}
		}
		if err := types.operationPresentation(*op, passwords); err != nil {
			return err
		}
		codes := make(map[foundryhttp.ErrorCode]bool)
		for _, code := range op.Errors {
			definition, exists := errors[code]
			if !exists || codes[code] {
				return invalid("invalid endpoint error reference")
			}
			if definition.DetailsType != "" && op.Route.Method == foundryhttp.HEAD {
				return invalid("HEAD operations cannot declare HTTP error details")
			}
			codes[code] = true
		}
		for code := range builtins {
			if !codes[code] {
				return invalid("endpoint omits a builtin failure")
			}
		}
		if cookie := op.RefreshCookie; cookie != nil {
			// A refresh cookie operation is a POST without idempotency, and one
			// that reads the cookie has no body.
			if err := cookie.Validate(); err != nil || op.Route.Method != foundryhttp.POST || op.Idempotency != nil || cookie.Reads && op.Body != nil {
				return invalid("invalid refresh cookie operation")
			}
		}
		if policy := op.Idempotency; policy != nil {
			if err := policy.Validate(); err != nil {
				return err
			}
			if !slices.Contains([]foundryhttp.Method{foundryhttp.POST, foundryhttp.PUT, foundryhttp.PATCH, foundryhttp.DELETE}, op.Route.Method) || op.Body != nil && op.Body.MediaType != "application/json" && op.Body.MediaType != "application/x-www-form-urlencoded" || op.Response != nil && (op.Response.File != nil || op.Response.MediaType != "application/json") {
				return invalid("idempotency has an incompatible transport")
			}
			if op.ErrorPresentation == nil {
				for _, declaration := range []foundryhttp.ErrorDeclaration{foundryhttp.IdempotencyBadKey, foundryhttp.IdempotencyMismatch, foundryhttp.IdempotencyInProgress, foundryhttp.IdempotencyCapacity, foundryhttp.IdempotencyUnavailable} {
					expected, _ := declaration.Description()
					if !codes[expected.Code] {
						return invalid("idempotency omits a declared outcome")
					}
					for _, actual := range d.Errors {
						if actual.Code == expected.Code && actual != expected {
							return invalid("idempotency outcome changed")
						}
					}
				}
			}
		}
		if presentation := op.ErrorPresentation; presentation != nil {
			for source := range presentation.Map {
				if !codes[source] {
					return invalid("strict operation omits a mapped source from errors")
				}
			}
			var direct []foundryhttp.ErrorDefinition
			for _, code := range op.Errors {
				if _, source := presentation.Map[code]; !source {
					direct = append(direct, errors[code])
				}
			}
			// The normalizer requires a one-field object and its scalar.
			// Supply those nodes from the already validated document graph.
			root := types[presentation.Shape]
			shape := contract.Schema{Root: presentation.Shape, Types: []contract.Type{root}}
			if len(root.Properties) == 1 {
				shape.Types = append(shape.Types, types[root.Properties[0].Type])
			}
			normalized, err := foundryhttp.NormalizeErrorPresentation(shape, presentation.Map, direct, errors, op.Idempotency != nil, op.Limits.Response, presentation.NoStore)
			if err != nil {
				return err
			}
			op.ErrorVariants = &normalized
		}
		slices.Sort(op.Errors)
	}
	slices.SortFunc(d.RawRoutes, func(a, b foundryhttp.RouteInfo) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(d.HTTP, func(a, b Operation) int { return cmp.Compare(a.Route.ID, b.Route.ID) })
	return nil
}

func validateRoute(route foundryhttp.RouteInfo) error {
	if route.Documentation != nil {
		if err := route.Documentation.Validate(); err != nil {
			return err
		}
	}
	if route.SignedURL != nil {
		if err := route.SignedURL.Validate(); err != nil {
			return err
		}
	}
	if !identifier.Semantic(string(route.ID)) || len(route.Path) > 16384 {
		return invalid("invalid route identity or path")
	}
	segments, err := httppath.Parse(route.Path)
	if err != nil {
		return err
	}
	if !slices.Contains([]foundryhttp.Method{foundryhttp.GET, foundryhttp.HEAD, foundryhttp.POST, foundryhttp.PUT, foundryhttp.PATCH, foundryhttp.DELETE, foundryhttp.OPTIONS, foundryhttp.TRACE}, route.Method) {
		return invalid("unsupported route method")
	}
	var parameters []string
	for _, segment := range segments {
		if segment.Name != "" {
			parameters = append(parameters, segment.Name)
		}
	}
	if !slices.Equal(parameters, route.Parameters) {
		return invalid("route parameter names disagree with pattern")
	}
	if route.Access != foundryhttp.Public && route.Access != foundryhttp.Guarded {
		return invalid("route access must be explicit")
	}
	if route.Access == foundryhttp.Guarded && (route.Authentication == nil || route.Authentication.Optional) {
		return invalid("guarded route has no required authentication")
	}
	if a := route.Authentication; a != nil {
		if err := a.Credential.Validate(); err != nil {
			return err
		}
		if !identifier.Semantic(string(a.Guard)) || !identifier.Semantic(string(a.Provider)) {
			return invalid("invalid authentication identity")
		}
		if route.Access != foundryhttp.Guarded && (a.RequiredScopes != nil || a.RequiredPermissions != nil || a.AnyOf != nil) {
			return invalid("public route cannot declare guard requirements")
		}
		if err := a.ValidateRequirements(); err != nil {
			return err
		}
	}
	return nil
}

func (types typeIndex) parameter(p Parameter) error {
	if err := p.Presentation.ValidateType(types[p.Type]); err != nil {
		return err
	}
	if p.Presentation.Kind == contract.PasswordPresentation && p.DefaultURL.IsSet() {
		return invalid("credential parameters cannot publish defaults")
	}
	if p.Name == "" || len(p.Name) > 16384 || !utf8.ValidString(p.Name) || strings.ContainsRune(p.Name, 0) || !types.has(p.Type) {
		return invalid("invalid parameter declaration")
	}
	if _, err := (foundryhttp.URLScalarInfo{Value: types[p.Type], Syntax: p.Syntax}).Normalize(); err != nil {
		return err
	}
	if value, present := p.DefaultURL.Get(); present && (p.Required || p.Repeated || len(value) > 16384 || !utf8.ValidString(value)) {
		return invalid("invalid parameter default")
	}
	if text, present := p.DefaultURL.Get(); present && p.Syntax != foundryhttp.CustomURLSyntax {
		typ := types[p.Type]
		data := []byte(text)
		if typ.Kind == contract.StringKind {
			data, _ = json.Marshal(text)
		}
		codec := contract.DefineJSONField[json.RawMessage](contract.Schema{Root: typ.ID, Types: []contract.Type{typ}})
		if _, err := codec.Decode(context.Background(), data, contract.JSONLimits{Bytes: 1 << 17, Depth: 1, Nodes: 2, Steps: 8, Issues: 1}); err != nil {
			return invalid("parameter default disagrees with its scalar")
		}
	}
	return nil
}

// operationStatus checks the success status contract: one 2xx status,
// declared JSON alternatives, or a bodiless redirect. The HTTP owners validate
// the status sets themselves.
func operationStatus(op *Operation) error {
	if op.Redirect {
		if foundryhttp.ValidateResponse(foundryhttp.RedirectResponse(op.Status)) != nil || op.Response != nil || op.Statuses != nil || op.Idempotency != nil {
			return invalid("invalid redirect response")
		}
		return nil
	}
	if op.Status < 200 || op.Status > 299 {
		return invalid("invalid endpoint status or limits")
	}
	if op.Statuses == nil {
		return nil
	}
	if op.Response == nil || op.Response.MediaType != "application/json" || op.Idempotency != nil || len(op.Statuses) == 0 || op.Statuses[0] != op.Status {
		return invalid("alternative statuses require a JSON response and the primary status first")
	}
	if err := foundryhttp.ValidateResponse(foundryhttp.JSONResponses(contract.StringJSON[string](), op.Statuses[0], op.Statuses[1:]...)); err != nil {
		return invalid("invalid alternative response statuses")
	}
	return nil
}

func (types typeIndex) payload(payload *Payload, input bool) error {
	if payload == nil {
		return nil
	}
	if payload.Raw != nil {
		media := payload.Raw.MediaTypes
		if !input || payload.File != nil || payload.Type != "" || len(payload.Parts) != 0 || len(payload.Fields) != 0 || len(payload.Example) != 0 || len(media) == 0 {
			return invalid("invalid raw request body")
		}
		if err := foundryhttp.ValidateBodyDescriptor(foundryhttp.RawRequestBody(media[0], media[1:]...)); err != nil {
			return err
		}
		if payload.MediaType != "" && (len(media) != 1 || payload.MediaType != string(media[0])) {
			return invalid("raw body media declarations disagree")
		}
		return nil
	}
	if len(payload.Example) != 0 {
		// The byte bound counts the compact encoding, because a decoded manifest
		// keeps the indentation of the document it was read from.
		var compact bytes.Buffer
		if payload.MediaType != "application/json" || json.Compact(&compact, payload.Example) != nil || compact.Len() > foundryhttp.MaxExampleBytes {
			return invalid("examples must be bounded JSON documents of a JSON payload")
		}
	}
	if payload.MediaType == "application/x-www-form-urlencoded" {
		if !input || payload.File != nil || payload.Type != "" || len(payload.Parts) != 0 {
			return invalid("invalid URL-encoded form contract")
		}
		seen := make(map[string]bool)
		for _, field := range payload.Fields {
			if seen[field.Name] || field.CatchAll || !httpquery.ValidName(field.Name) {
				return invalid("invalid or duplicate form field")
			}
			seen[field.Name] = true
			if err := types.parameter(field); err != nil {
				return err
			}
		}
		return nil
	}
	if len(payload.Fields) != 0 {
		return invalid("form fields require URL-encoded media")
	}
	if payload.File != nil {
		if input || payload.Type != "" || len(payload.Parts) != 0 || len(payload.File.MediaTypes) == 0 || len(payload.File.MediaTypes) > 16 {
			return invalid("invalid file response")
		}
		for _, media := range payload.File.MediaTypes {
			if err := media.Validate(); err != nil {
				return err
			}
		}
		if payload.MediaType != "" && (len(payload.File.MediaTypes) != 1 || payload.MediaType != string(payload.File.MediaTypes[0])) {
			return invalid("file media declarations disagree")
		}
		return nil
	}
	if payload.MediaType == "application/json" {
		if !types.has(payload.Type) || len(payload.Parts) != 0 {
			return invalid("invalid JSON payload reference")
		}
		return nil
	}
	if payload.MediaType == foundryhttp.EventStreamMediaType {
		// Server-sent events carry JSON data of the referenced type.
		if input || !types.has(payload.Type) || len(payload.Parts) != 0 || len(payload.Example) != 0 {
			return invalid("invalid event stream response")
		}
		return nil
	}
	if payload.MediaType != "multipart/form-data" || !input || payload.Type != "" || len(payload.Parts) == 0 || len(payload.Parts) > 1024 {
		return invalid("invalid payload media contract")
	}
	seen := make(map[string]bool)
	for _, part := range payload.Parts {
		if !httpquery.ValidName(part.Name) || seen[part.Name] || part.CatchAll {
			return invalid("invalid multipart part")
		}
		seen[part.Name] = true
		switch part.Kind {
		case foundryhttp.MultipartText:
			if err := types.parameter(part.Parameter); err != nil {
				return err
			}
		case foundryhttp.MultipartJSON:
			if err := types.presentation(part.Type, part.Presentation); err != nil {
				return err
			}
			if !types.has(part.Type) || part.Syntax != "" || part.DefaultURL.IsSet() {
				return invalid("invalid JSON multipart part")
			}
		case foundryhttp.MultipartFile:
			if err := part.Presentation.ValidateFile(); err != nil {
				return err
			}
			if part.Type != "" || part.Syntax != "" || part.DefaultURL.IsSet() {
				return invalid("invalid file multipart part")
			}
		default:
			return invalid("unknown multipart part kind")
		}
	}
	return nil
}

func extractFileConstraints(val *validation.Description, fieldName string, multipartLimits foundryhttp.MultipartLimits) ([]string, []string, int64) {
	maxBytes := multipartLimits.FileBytes
	if val == nil {
		return nil, nil, maxBytes
	}
	var fileMaxSize int64
	var mimes []string
	var exts []string

	// The rules of a part sit under the request location "body", then the part's own field.
	const outside, inBody, inPart = 0, 1, 2
	var walk func(node validation.Description, at int)
	walk = func(node validation.Description, at int) {
		if node.Kind == validation.WhenKind || node.Kind == validation.UnlessKind {
			return
		}
		if node.Kind == validation.FieldKind && at != inPart {
			if node.Field != [...]string{outside: "body", inBody: fieldName}[at] {
				return
			}
			at++
		}
		if at == inPart && node.Spec != nil {
			switch node.Spec.ID {
			case "foundry.file_content_types":
				for _, p := range node.Spec.Parameters {
					if p.Name == "values" {
						var list []string
						if err := json.Unmarshal(p.Value, &list); err == nil {
							mimes = append(mimes, list...)
						}
					}
				}
			case "foundry.file_kinds", "foundry.image_kinds":
				for _, p := range node.Spec.Parameters {
					if p.Name == "kinds" {
						var kinds []validation.FileKind
						if err := json.Unmarshal(p.Value, &kinds); err == nil {
							for _, kind := range kinds {
								exts = append(exts, kind.Extension)
							}
						}
					}
				}
			case "foundry.file_extensions":
				for _, p := range node.Spec.Parameters {
					if p.Name == "values" {
						var list []string
						if err := json.Unmarshal(p.Value, &list); err == nil {
							exts = append(exts, list...)
						}
					}
				}
			case "foundry.file_max_size":
				for _, p := range node.Spec.Parameters {
					if p.Name == "bytes" {
						var size int64
						if err := json.Unmarshal(p.Value, &size); err == nil && size > 0 {
							if fileMaxSize == 0 || size < fileMaxSize {
								fileMaxSize = size
							}
						}
					}
				}
			}
		}
		for _, child := range node.Children {
			walk(child, at)
		}
	}
	walk(*val, outside)

	if fileMaxSize > 0 && (maxBytes == 0 || fileMaxSize < maxBytes) {
		maxBytes = fileMaxSize
	}
	var contentTypes, extensions []string
	if len(mimes) > 0 {
		slices.Sort(mimes)
		contentTypes = slices.Compact(mimes)
	}
	if len(exts) > 0 {
		slices.Sort(exts)
		extensions = slices.Compact(exts)
	}
	return contentTypes, extensions, maxBytes
}
