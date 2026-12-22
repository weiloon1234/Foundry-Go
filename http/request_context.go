package http

import "time"

import (
	"context"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/internal/httpheader"
	"github.com/weiloon1234/Foundry-Go/model"
)

// RequestIDHeader is the X-Request-ID response header in which the server returns
// the request ID it generated. A value sent by the client is ignored.
const RequestIDHeader = httpheader.RequestID

// RequestID returns the request's typed correlation ID from shared attribution.
// Outside a request/attributed operation it returns the empty ID. HTTP generates
// its own ID rather than trusting an incoming correlation header.
func RequestID(ctx context.Context) attribution.RequestID {
	return attribution.FromContext(ctx).Request().ID
}

type requestIdentity struct{}

// prepareRequest establishes fresh anonymous request attribution. It never
// inherits an application-level subject or trusts forwarding headers. Guards
// may later enrich this same immutable origin with a concrete authenticated model.
func prepareRequest(r *stdhttp.Request) (*stdhttp.Request, error) {
	return prepareRequestAt(r, time.Now())
}

func prepareRequestAt(r *stdhttp.Request, now time.Time) (*stdhttp.Request, error) {
	id, err := model.NewIDAt[requestIdentity](now)
	if err != nil {
		return r, InternalError.WithCause(err)
	}
	metadata := attribution.Request{ID: attribution.RequestID(id.String())}
	origin, err := (attribution.Origin{}).WithRequest(metadata)
	if err != nil {
		return r, InternalError.WithCause(err)
	}
	ctx, err := attribution.WithContext(r.Context(), origin)
	if err != nil {
		return r, InternalError.WithCause(err)
	}
	r = r.WithContext(ctx)
	// Transport metadata is sanitized, never a reason to reject a request: a
	// malformed or oversized User-Agent must not fail health checks or routes.
	metadata.UserAgent = attribution.SanitizeUserAgent(r.UserAgent())
	metadata.IP = PeerIP(r)
	origin, err = origin.WithRequest(metadata)
	if err != nil {
		return r, InternalError.WithCause(err)
	}
	ctx, err = attribution.WithContext(ctx, origin)
	if err != nil {
		return r, InternalError.WithCause(err)
	}
	return r.WithContext(ctx), nil
}
