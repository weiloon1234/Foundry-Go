// Package openapi renders OpenAPI from the shared validated client manifest.
// It owns no parallel request, response, permission or validation declaration.
package openapi

import (
	"encoding/json"
	"maps"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/contractname"
	"github.com/weiloon1234/Foundry-Go/internal/httppath"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// SpecificationVersion is the OpenAPI version that Render writes.
const SpecificationVersion = "3.1.1"

// Options describe the consumer API. Servers are optional base URLs, either
// absolute http(s) URLs without credentials, query or fragment, or paths
// relative to the document such as "/api".
type Options struct {
	// Title is the document's info.title; it is required and must not be blank.
	Title string
	// APIVersion is the document's info.version; it is required and must not be blank.
	APIVersion string
	// Servers fills the document's servers list; empty leaves the list out. At most MaxServers entries.
	Servers []Server
}

// Server is one OpenAPI server entry.
type Server struct {
	// URL is an http(s) URL or a path starting with "/", at most 2048 bytes, without credentials, query or
	// fragment.
	URL string
	// Description is the optional text shown for the server.
	Description string
}

// MaxServers bounds Options.Servers.
const MaxServers = 16

// Validate checks the required title and version and every server entry.
func (o Options) Validate() error {
	if !validText(o.Title) || !validText(o.APIVersion) {
		return safeerror.NewFault(fault.Invalid, "OpenAPI requires a title and API version")
	}
	if len(o.Servers) > MaxServers {
		return safeerror.NewFault(fault.Invalid, "OpenAPI servers exceed MaxServers")
	}
	for _, server := range o.Servers {
		if !server.valid() {
			return safeerror.NewFault(fault.Invalid, "OpenAPI server requires an http(s) URL or absolute path without credentials, query or fragment")
		}
	}
	return nil
}

func (s Server) valid() bool {
	if s.URL == "" || len(s.URL) > 2048 || !utf8.ValidString(s.URL) || strings.ContainsAny(s.URL, " \t\r\n") {
		return false
	}
	if s.Description != "" && !validText(s.Description) {
		return false
	}
	parsed, err := url.Parse(s.URL)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Contains(s.URL, "#") {
		return false
	}
	if parsed.Scheme == "" {
		return parsed.Host == "" && strings.HasPrefix(s.URL, "/")
	}
	return (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

type object = map[string]any

type renderer struct {
	document manifest.Document
	refBase  string
	onRef    func(string)
	names    map[contract.TypeID]string
	types    map[contract.TypeID]contract.Type
	variants map[contract.TypeID][]string
	// schemas are the rendered components and references counts, by component
	// name, the places that refer to each. Only a document needs them.
	schemas    object
	references map[string]int
}

func newSchemaRenderer(types []contract.Type, refBase string) (renderer, error) {
	names, err := contractname.Schemas(types, nil)
	if err != nil {
		return renderer{}, err
	}
	r := renderer{
		refBase:  refBase,
		names:    names,
		types:    make(map[contract.TypeID]contract.Type, len(types)),
		variants: make(map[contract.TypeID][]string),
	}
	for _, typ := range types {
		r.types[typ.ID] = typ
	}
	occupied := make(map[string]bool, len(names))
	for _, name := range names {
		occupied[name] = true
	}
	for _, typ := range types {
		for i := range typ.Variants {
			name := names[typ.ID] + "_variant_" + strconv.Itoa(i)
			for occupied[name] {
				name += "_"
			}
			occupied[name] = true
			r.variants[typ.ID] = append(r.variants[typ.ID], name)
		}
	}
	return r, nil
}

// Render returns deterministic JSON with named schemas and operation IDs from
// registered descriptors. Title and APIVersion describe the consumer API and
// are required; they are not inferred from a module path or framework version.
//
// Plain bounds that an operation's validation enforces, such as Min, MaxLength
// or a page size, appear as standard keywords beside the reference to the type:
// on the parameter, the form field or the property of a request DTO. A property
// of a DTO that also appears elsewhere, such as in a response, has none, because
// the bound would describe the other place too. The query, headers and body of an
// operation with a preparation hook have none, because its rules judge the
// prepared values. The complete rules are in x-foundry-validation.
func Render(source *manifest.Manifest, options Options) ([]byte, error) {
	if err := options.Validate(); err != nil {
		return nil, err
	}
	document, err := source.Snapshot()
	if err != nil {
		return nil, err
	}
	r, err := newSchemaRenderer(document.Types, "#/components/schemas/")
	if err != nil {
		return nil, err
	}
	r.document = document
	schemas, paths, security := object{}, object{}, object{}
	r.schemas, r.references = schemas, make(map[string]int)
	r.onRef = func(name string) { r.references[name]++ }
	bodies := make(map[contract.TypeID][]limitedBody)
	tags := make(map[string]bool)
	pathShapes := make(map[string]string)
	for _, typ := range document.Types {
		for i, variant := range typ.Variants {
			schemas[r.variants[typ.ID][i]] = r.taggedVariant(typ, variant)
		}
	}
	for _, typ := range document.Types {
		schemas[r.names[typ.ID]] = r.schema(typ)
	}
	for _, op := range document.HTTP {
		path := openAPIPath(op.Route.Path)
		segments, _ := httppath.Parse(op.Route.Path)
		var shape strings.Builder
		for _, segment := range segments {
			shape.WriteByte('/')
			if segment.Name == "" {
				shape.WriteString(url.PathEscape(segment.Literal))
			} else {
				shape.WriteString("{}")
			}
		}
		if previous, exists := pathShapes[shape.String()]; exists && previous != path {
			return nil, safeerror.NewFault(fault.Conflict, "OpenAPI cannot represent different parameter names at the same path position")
		}
		pathShapes[shape.String()] = path
		item, found := paths[path].(object)
		if !found {
			item = object{}
			paths[path] = item
		}
		method := strings.ToLower(string(op.Route.Method))
		if _, duplicate := item[method]; duplicate {
			return nil, safeerror.NewFault(fault.Conflict, "OpenAPI path/method collision")
		}
		operation := object{"operationId": string(op.Route.ID), "x-foundry-client-name": op.Name, "x-foundry-access": op.Route.Access, "x-foundry-limits": op.Limits}
		if documentation := op.Route.Documentation; documentation != nil {
			if documentation.Summary != "" {
				operation["summary"] = documentation.Summary
			}
			if documentation.Description != "" {
				operation["description"] = documentation.Description
			}
			if len(documentation.Tags) != 0 {
				operation["tags"] = documentation.Tags
				for _, tag := range documentation.Tags {
					tags[tag] = true
				}
			}
			if documentation.Deprecated {
				operation["deprecated"] = true
			}
		}
		if op.Preparation {
			operation["x-foundry-request-preparation"] = true
		}
		if op.FileTransferBytes != 0 {
			operation["x-foundry-file-transfer-bytes"] = op.FileTransferBytes
		}
		input := inputLimits(op)
		parameters := make([]any, 0, len(op.Path)+len(op.Query)+len(op.Headers))
		for _, p := range op.Path {
			parameters = append(parameters, r.parameter(p, "path", input.at("path")))
		}
		for _, p := range op.Query {
			parameters = append(parameters, r.parameter(p, "query", input.at("query")))
		}
		for _, p := range op.Headers {
			parameter := r.parameter(p, "header", input.at("headers"))
			parameter["description"] = "One ASCII field value, with interior HTAB allowed and no outer whitespace. Duplicate field lines are rejected. Declared name and value bytes count toward the operation's header limits."
			parameters = append(parameters, parameter)
		}
		if policy := op.Idempotency; policy != nil {
			operation["x-foundry-idempotency"] = policy
			parameters = append(parameters, object{"name": policy.Header, "in": "header", "required": true, "schema": object{"type": "string", "minLength": policy.MinKeyBytes, "maxLength": policy.MaxKeyBytes, "pattern": policy.KeyPattern}, "description": "Reuse this key only for the same logical submission and trusted caller scope."})
		}
		if signed := op.Route.SignedURL; signed != nil {
			operation["x-foundry-signed-url"] = signed
			for _, name := range []string{signed.ExpiresParameter, signed.SignatureParameter} {
				required := name == signed.SignatureParameter || !signed.Permanent
				parameters = append(parameters, object{"name": name, "in": "query", "required": required, "schema": object{"type": "string"}, "description": "Supplied by the server's signed URL"})
			}
		}
		if len(parameters) != 0 {
			operation["parameters"] = parameters
		}
		if op.Body != nil {
			content := r.content(*op.Body, input.at("body"))
			operation["requestBody"] = object{"required": true, "content": content}
			if id := op.Body.Type; id != "" {
				bodies[id] = append(bodies[id], limitedBody{content[op.Body.MediaType].(object)["schema"].(object), input.at("body")})
			}
		}
		if op.Validation != nil {
			operation["x-foundry-validation"] = op.Validation
		}
		// Each alternative pairs one credential option with one cookie option; an
		// empty option means the operation also accepts the request without it.
		cookies, credentials := []object{{}}, []object{{}}
		if cookie := op.RefreshCookie; cookie != nil {
			operation["x-foundry-refresh-cookie"] = cookie
			if cookie.Reads {
				name := "RefreshCookie_" + contractname.Symbol(string(cookie.Name))
				security[name] = object{"type": "apiKey", "in": "cookie", "name": string(cookie.Name)}
				cookies = []object{{name: []string{}}}
				if cookie.Optional {
					// A cookie logout also succeeds without the cookie.
					cookies = append(cookies, object{})
				}
			}
		}
		if a := op.Route.Authentication; a != nil {
			operation["x-foundry-authentication"] = a
			name := "Credential_" + contractname.Symbol(string(a.Credential.Source)+"/"+string(a.Credential.Kind)+"/"+a.Credential.Name)
			scheme := object{"type": "http", "scheme": "bearer"}
			if a.Credential.Kind == foundryhttp.CookieCredentialKind {
				scheme = object{"type": "apiKey", "in": "cookie", "name": a.Credential.Name}
			}
			if a.Credential.Kind == foundryhttp.TicketCredentialKind {
				scheme = object{"type": "apiKey", "in": "query", "name": a.Credential.Name}
			}
			if existing, present := security[name]; present {
				scheme = existing.(object)
			}
			security[name] = scheme
			credentials = []object{{name: []string{}}}
			if a.AnyOf != nil {
				scheme["description"] = "Foundry requirement roles use scope:<name> for verified credential grants and permission:<name> for current actor permissions. Every role in one security requirement must pass; security requirements are alternatives. See x-foundry-authentication for the exact declaration. These labels are not credential values or OAuth scopes."
				credentials = make([]object, len(a.AnyOf))
				for i, alternative := range a.AnyOf {
					roles := make([]string, 0, len(alternative.RequiredScopes)+len(alternative.RequiredPermissions))
					for _, scope := range alternative.RequiredScopes {
						roles = append(roles, "scope:"+string(scope))
					}
					for _, permission := range alternative.RequiredPermissions {
						roles = append(roles, "permission:"+string(permission))
					}
					credentials[i] = object{name: roles}
				}
			}
			if a.Optional {
				// Anonymous access still presents a required refresh cookie.
				credentials = append(credentials, object{})
			}
		}
		if len(cookies[0])+len(credentials[0]) > 0 {
			requirements := make([]any, 0, len(cookies)*len(credentials))
			for _, credential := range credentials {
				for _, cookie := range cookies {
					requirement := maps.Clone(credential)
					maps.Copy(requirement, cookie)
					requirements = append(requirements, requirement)
				}
			}
			operation["security"] = requirements
		}
		var responses object
		if op.ErrorVariants != nil {
			responses = r.presentationErrors(op)
		} else {
			responses = r.errors(op.Errors)
		}
		success := object{"description": "Successful response"}
		if op.Response != nil && op.Route.Method != foundryhttp.HEAD {
			success["content"] = r.content(*op.Response, nil)
		}
		if policy := op.Idempotency; policy != nil {
			if len(policy.ApplicationHeaders) > 0 {
				headers := object{}
				for _, name := range policy.ApplicationHeaders {
					headers[string(name)] = object{"schema": object{"type": "string", "maxLength": 4096}, "description": "Captured application header, preserved on replay"}
				}
				success["headers"] = headers
			}
			for _, status := range []string{"409", "429", "503"} {
				if response, ok := responses[status].(object); ok && op.ErrorVariants == nil {
					response["headers"] = object{"Retry-After": object{"schema": object{"type": "integer", "minimum": 1, "maximum": 300}, "description": "Bounded retry delay for in-progress or unavailable outcomes; reuse the same key"}}
				}
			}
		}
		if cookie := op.RefreshCookie; cookie != nil {
			// Never an example value: the header only names the cookie.
			if cookie.Sets || cookie.Clears {
				success["headers"] = object{"Set-Cookie": object{"schema": object{"type": "string"}, "description": refreshCookieHeader(*cookie)}}
			}
			if response, ok := responses["401"].(object); ok && (cookie.Reads || cookie.Clears) {
				clears := "Clears the " + string(cookie.Name) + " refresh cookie"
				if !cookie.Reads {
					// A guarded logout's authentication 401 precedes its cookie handling.
					clears += " when the handler rejects the request; an authentication failure keeps it"
				}
				setResponseHeader(response, "Set-Cookie", object{"schema": object{"type": "string"}, "description": clears})
			}
		}
		responses[strconv.Itoa(op.Status)] = success
		for _, status := range op.Statuses {
			// Alternative statuses share one declared representation.
			alternative := make(object, len(success))
			for key, value := range success {
				alternative[key] = value
			}
			responses[strconv.Itoa(status)] = alternative
		}
		if op.Redirect {
			// A redirect has no body; its target is the Location header.
			responses[strconv.Itoa(op.Status)] = object{"description": "Redirect to a location on this origin", "headers": object{"Location": object{"required": true, "schema": object{"type": "string", "format": "uri-reference"}, "description": "Relative URL on this origin"}}}
		}
		if op.Response != nil && op.Response.File != nil && op.Response.File.Seekable {
			partial := r.content(*op.Response, nil)
			partial["multipart/byteranges"] = object{"schema": object{"type": "string", "format": "binary"}}
			responses["206"] = object{"description": "Partial representation", "content": partial}
			responses["304"] = object{"description": "Representation has not changed"}
		}
		if op.ErrorVariants != nil && op.ErrorVariants.NoStore {
			for _, response := range responses {
				setResponseHeader(response.(object), "Cache-Control", noStoreHeader())
			}
		}
		if op.Route.Method == foundryhttp.HEAD {
			for _, response := range responses {
				delete(response.(object), "content")
			}
		}
		operation["responses"] = responses
		item[method] = operation
	}
	// The references are complete here; the bounds add none that counts.
	r.onRef = nil
	r.limitBodies(bodies)
	components := object{"schemas": schemas}
	if len(security) != 0 {
		components["securitySchemes"] = security
	}
	result := object{"openapi": SpecificationVersion, "info": object{"title": options.Title, "version": options.APIVersion}, "paths": paths, "components": components, "x-foundry-manifest-version": document.Version}
	if len(options.Servers) != 0 {
		servers := make([]any, 0, len(options.Servers))
		for _, server := range options.Servers {
			entry := object{"url": server.URL}
			if server.Description != "" {
				entry["description"] = server.Description
			}
			servers = append(servers, entry)
		}
		result["servers"] = servers
	}
	if len(tags) != 0 {
		names := make([]string, 0, len(tags))
		for tag := range tags {
			names = append(names, tag)
		}
		sort.Strings(names)
		list := make([]any, 0, len(names))
		for _, name := range names {
			list = append(list, object{"name": name})
		}
		result["tags"] = list
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(data) >= manifest.MaxBytes {
		return nil, safeerror.NewFault(fault.Invalid, "OpenAPI output exceeds its byte budget")
	}
	return append(data, '\n'), nil
}

func validText(text string) bool {
	return strings.TrimSpace(text) != "" && len(text) <= 16384 && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func openAPIPath(pattern string) string {
	segments, _ := httppath.Parse(pattern)
	parts := make([]string, 0, len(segments))
	for _, segment := range segments {
		if segment.Name != "" {
			parts = append(parts, "{"+segment.Name+"}")
		} else {
			parts = append(parts, url.PathEscape(segment.Literal))
		}
	}
	return "/" + strings.Join(parts, "/")
}

func (r renderer) refName(name string) string {
	if r.onRef != nil {
		r.onRef(name)
	}
	return r.refBase + name
}

func (r renderer) ref(id contract.TypeID) object {
	return object{"$ref": r.refName(r.names[id])}
}

// parameter renders p with its bounds among those of its location.
func (r renderer) parameter(p manifest.Parameter, location string, group *limits) object {
	schema := r.ref(p.Type)
	if p.Syntax == foundryhttp.CustomURLSyntax {
		schema = object{"type": "string", "x-foundry-value": r.ref(p.Type)}
		nonEmptyString(schema, r.types[p.Type])
	}
	// A repeated parameter's hint describes each element, as in the manifest.
	presentationSchema(schema, p.Presentation)
	if p.Repeated {
		schema = object{"type": "array", "items": schema}
		if p.Required {
			schema["minItems"] = 1
		}
	}
	if text, present := p.DefaultURL.Get(); present {
		schema["default"] = r.urlDefault(p, text)
	}
	r.limitParameter(schema, p, group.at(p.Name))
	result := object{"name": p.Name, "in": location, "required": p.Required, "schema": schema, "x-foundry-url-syntax": p.Syntax}
	if location == "query" {
		result["style"], result["explode"] = "form", true
	} else {
		result["style"], result["explode"] = "simple", false
	}
	if p.CatchAll {
		result["x-foundry-catch-all"] = true
	}
	return result
}

func (r renderer) urlDefault(p manifest.Parameter, text string) any {
	if p.Syntax == foundryhttp.CustomURLSyntax {
		return text
	}
	switch r.types[p.Type].Kind {
	case contract.BooleanKind:
		return text == "true"
	case contract.IntegerKind, contract.NumberKind:
		return json.Number(text)
	default:
		return text
	}
}

// content renders a payload with the bounds of its named fields. Those of a JSON
// body wait for limitBodies.
func (r renderer) content(payload manifest.Payload, body *limits) object {
	if payload.Raw != nil {
		content := object{}
		for _, media := range payload.Raw.MediaTypes {
			content[string(media)] = object{"schema": object{"type": "string", "format": "binary"}}
		}
		return content
	}
	if payload.File != nil {
		content := object{}
		for _, media := range payload.File.MediaTypes {
			content[string(media)] = object{"schema": object{"type": "string", "format": "binary"}}
		}
		return content
	}
	if payload.MediaType == foundryhttp.EventStreamMediaType {
		// OpenAPI 3.1 has no schema for an event sequence; each event's data
		// is the referenced JSON value.
		return object{payload.MediaType: object{"schema": object{"type": "string"}, "x-foundry-event-data": r.ref(payload.Type)}}
	}
	if payload.Type != "" {
		media := object{"schema": r.ref(payload.Type)}
		if len(payload.Example) != 0 {
			media["example"] = payload.Example
		}
		return object{payload.MediaType: media}
	}
	if payload.MediaType == "application/x-www-form-urlencoded" {
		properties, encodings := object{}, object{}
		required := []string{}
		for _, field := range payload.Fields {
			parameter := r.parameter(field, "query", body)
			properties[field.Name] = parameter["schema"]
			encodings[field.Name] = object{"style": "form", "explode": true}
			if field.Required {
				required = append(required, field.Name)
			}
		}
		schema := object{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) != 0 {
			schema["required"] = required
		}
		return object{payload.MediaType: object{"schema": schema, "encoding": encodings}}
	}
	properties, encodings := object{}, object{}
	required := make([]string, 0)
	for _, part := range payload.Parts {
		schema := object{"type": "string", "format": "binary"}
		encoding := object{"style": "form", "explode": true}
		switch part.Kind {
		case foundryhttp.MultipartText:
			schema = r.ref(part.Type)
			if part.Syntax == foundryhttp.CustomURLSyntax {
				schema = object{"type": "string", "x-foundry-value": r.ref(part.Type)}
			}
			encoding["contentType"] = "text/plain"
		case foundryhttp.MultipartJSON:
			schema = r.ref(part.Type)
			encoding["contentType"] = "application/json"
		}
		presentationSchema(schema, part.Presentation)
		if part.Repeated {
			schema = object{"type": "array", "items": schema}
			if part.Required {
				schema["minItems"] = 1
			}
		}
		if text, present := part.DefaultURL.Get(); present {
			schema["default"] = r.urlDefault(part.Parameter, text)
		}
		r.limitParameter(schema, part.Parameter, body.at(part.Name))
		properties[part.Name], encodings[part.Name] = schema, encoding
		if part.Required {
			required = append(required, part.Name)
		}
	}
	schema := object{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) != 0 {
		schema["required"] = required
	}
	return object{payload.MediaType: object{"schema": schema, "encoding": encodings}}
}

func (r renderer) errors(allowed []foundryhttp.ErrorCode) object {
	set := make(map[foundryhttp.ErrorCode]bool)
	for _, code := range allowed {
		set[code] = true
	}
	groups := make(map[int][]foundryhttp.ErrorDefinition)
	for _, definition := range r.document.Errors {
		if set[definition.Code] {
			groups[definition.Status] = append(groups[definition.Status], definition)
		}
	}
	result := object{}
	for status, definitions := range groups {
		sort.Slice(definitions, func(i, j int) bool { return definitions[i].Code < definitions[j].Code })
		codes, plain := make([]string, 0, len(definitions)), make([]string, 0, len(definitions))
		for _, definition := range definitions {
			codes = append(codes, string(definition.Code))
			if definition.DetailsType == "" {
				plain = append(plain, string(definition.Code))
			}
		}
		schema := r.errorCodes(status, codes)
		if len(plain) != len(codes) {
			branches := make([]any, 0, len(definitions))
			for _, definition := range definitions {
				if definition.DetailsType != "" {
					branches = append(branches, r.detailedError(definition))
				} else if len(plain) != 0 {
					branches = append(branches, r.errorCodes(status, plain))
					plain = nil
				}
			}
			schema = object{"oneOf": branches}
		}
		result[strconv.Itoa(status)] = object{"description": strings.Join(codes, ", "), "content": object{"application/json": object{"schema": schema}}}
	}
	return result
}

func refreshCookieHeader(cookie foundryhttp.RefreshCookieInfo) string {
	if cookie.Clears {
		return "Clears the " + string(cookie.Name) + " refresh cookie"
	}
	return "Sets the " + string(cookie.Name) + " refresh cookie (HttpOnly, Secure, SameSite=Strict) for a renewable credential"
}
