package openapi

import (
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/httpheader"
)

func setResponseHeader(response object, name string, header object) {
	headers, ok := response["headers"].(object)
	if !ok {
		headers = object{}
		response["headers"] = headers
	}
	for existing := range headers {
		if strings.EqualFold(name, existing) {
			delete(headers, existing)
			break
		}
	}
	headers[name] = header
}

func noStoreHeader() object {
	return object{"required": true, "schema": object{"type": "string", "const": "no-store"}}
}

func (r renderer) presentationErrors(op manifest.Operation) object {
	p := op.ErrorVariants
	responses := object{}
	for i := 0; i < len(p.Variants); {
		status := p.Variants[i].Status
		var codes []string
		headers := object{"Cache-Control": noStoreHeader()}
		// A route or global limiter can admit the request before any downstream
		// failure. Early refusals may omit all three headers.
		for _, name := range []string{httpheader.RateLimit, httpheader.RateLimitRemaining, httpheader.RateLimitReset} {
			headers[name] = object{"schema": object{"type": "integer", "minimum": 0}}
		}
		var retryMax int
		for ; i < len(p.Variants) && p.Variants[i].Status == status; i++ {
			v := p.Variants[i]
			codes = append(codes, string(v.Code))
			for _, producer := range v.Producers {
				bound := producer.RetryAfterMaximum
				if retryMax >= 0 && (bound < 0 || bound > retryMax) {
					retryMax = bound
				}
				switch producer.Source {
				case h.Unauthenticated:
					if auth := op.Route.Authentication; auth != nil && auth.Credential.Kind != h.TicketCredentialKind {
						headers["WWW-Authenticate"] = object{"schema": object{"type": "string"}}
					}
				case h.RangeNotSatisfiable:
					if op.Response != nil && op.Response.File != nil && op.Response.File.Seekable {
						headers["Content-Range"] = object{"schema": object{"type": "string"}}
					}
				case h.MethodNotAllowed:
					headers["Allow"] = object{"schema": object{"type": "string"}}
				}
			}
		}
		if retryMax != 0 {
			schema := object{"type": "integer", "minimum": 1}
			if retryMax > 0 {
				schema["maximum"] = retryMax
			}
			headers["Retry-After"] = object{"schema": schema}
		}
		response := object{"description": strings.Join(codes, ", "), "headers": headers}
		if op.Route.Method != h.HEAD {
			// JSON Schema 2020-12 applies the reference and the per-status
			// constraint together. Closure and requiredness come from the DTO.
			body := r.ref(p.Shape)
			body["properties"] = object{p.Field: object{"enum": codes}}
			response["content"] = object{"application/json": object{"schema": body}}
		}
		responses[strconv.Itoa(status)] = response
	}
	return responses
}
