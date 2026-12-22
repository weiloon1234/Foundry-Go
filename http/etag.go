package http

import (
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ETagMiddlewareID is the ID under which route metadata lists the ETags middleware.
const ETagMiddlewareID MiddlewareID = "foundry.etag"

// ETags computes a validator for bounded, complete successful GET responses. HEAD and
// unsafe methods retain their native handler behavior. Streaming, overflow,
// existing validators, trailers, full-duplex I/O and large captures that cannot
// obtain capacity within AdmissionWait pass through without a validator. A body
// written once with its declared Content-Length (typed JSON) is hashed in place.
// A handler is executed once; this middleware does not cache response bodies.
func ETags(config ETagConfig) Middleware {
	err := config.Validate()
	return presentationAwareMiddleware(ETagMiddlewareID, func(next stdhttp.Handler, hasStrict bool) (stdhttp.Handler, error) {
		if err != nil {
			return nil, err
		}
		slots := admission.New(config.MaxConcurrent)
		return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
			if r.Method != stdhttp.MethodGet || r.Header.Get("Upgrade") != "" || len(r.Header.Values("Range")) != 0 {
				next.ServeHTTP(w, r)
				return
			}
			var strict *strictResponse
			if hasStrict {
				strict = writerPresentation(w)
			}
			if strict != nil && strict.noStore {
				next.ServeHTTP(w, r)
				return
			}
			response := &etagResponse{
				strict: strict, native: w, request: r, header: w.Header().Clone(),
				buffer: responseBuffer{limit: config.MaxBytes}, declared: -1,
				slots: slots, wait: config.AdmissionWait,
			}
			defer response.release()
			next.ServeHTTP(responseCapabilities(response), r)
			if err := response.finish(); err != nil {
				logRouteFailure(r, "HTTP automatic ETag response could not finish", safeerror.WrapFailure(fault.Internal, "response transfer failed", err))
				panic(stdhttp.ErrAbortHandler)
			}
		}), nil
	})
}
