package http

import (
	"context"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/attribution"
)

// Keep the limiter or locale resolver's deadline and cancellation while hiding
// values that might expose a writer, body, connection or mutable request.
type callbackCancellation struct{ context.Context }

// Value isolates the callback from values on the original request context.
func (callbackCancellation) Value(any) any { return nil }

func callbackRequest(r *stdhttp.Request, ctx context.Context) *stdhttp.Request {
	if selectedPresentation(ctx) == nil {
		return r.WithContext(ctx)
	}
	view := &stdhttp.Request{
		Method: r.Method, Host: r.Host, RequestURI: r.RequestURI,
		Header: r.Header.Clone(), RemoteAddr: r.RemoteAddr, ContentLength: r.ContentLength,
		Proto: r.Proto, ProtoMajor: r.ProtoMajor, ProtoMinor: r.ProtoMinor,
	}
	if r.URL != nil {
		location := *r.URL
		if location.User != nil {
			user := *location.User
			location.User = &user
		}
		view.URL = &location
	}
	// FromContext returns a validated, immutable origin, including the client
	// address chosen by TrustedProxy and the identity of a dispatched actor.
	meta, _ := attribution.WithContext(callbackCancellation{ctx}, attribution.FromContext(ctx))
	return view.WithContext(meta)
}
