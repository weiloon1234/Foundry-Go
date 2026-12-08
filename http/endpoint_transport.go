package http

import (
	"context"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
)

type endpointTransport struct {
	responseKind        payloadKind
	responseStatus      int
	strict              bool
	credentials         bool
	clearsRefreshCookie bool
	readsRefreshCookie  bool
	cookie              *RefreshCookie
	files               FileResponseLimits
	browserResponse     bool
}

func (t endpointTransport) preflight(w stdhttp.ResponseWriter, r *stdhttp.Request, strict *strictResponse) (stdhttp.ResponseWriter, *stdhttp.Request, bool) {
	if t.responseKind == payloadEvents {
		r = withLastEventID(r)
	}
	ctx := r.Context()
	cookie := t.cookie
	if (t.credentials || cookie != nil) && !checkCredentialRequest(w, r) {
		return w, r, false
	}
	if cookie != nil {
		// Origin protection precedes reading, so a cross-site request can
		// neither use nor clear the cookie.
		if err := cookie.csrf.check(r); err != nil {
			writeRoutingError(w, r, err)
			return w, r, false
		}
		if t.readsRefreshCookie || t.clearsRefreshCookie {
			clear, err := cookie.clear()
			if err != nil {
				writeRoutingError(w, r, InternalError.WithCause(err))
				return w, r, false
			}
			if strict != nil {
				cookies := &strict.credentials
				cookies.request = r
				cookies.clearOnUnauthorized = clear
			} else {
				w = &refreshClearingWriter{ResponseWriter: w, clear: clear}
			}
		}
	}
	if err := bindBrowserResponse(ctx, t.browserResponse); err != nil {
		writeRoutingError(w, r, err)
		return w, r, false
	}
	if t.responseKind == payloadDownload {
		if err := t.files.checkRange(r.Header.Values("Range")); err != nil {
			writeRoutingError(w, r, err)
			return w, r, false
		}
	}
	return w, r, true
}

func (t endpointTransport) publish(w stdhttp.ResponseWriter, r *stdhttp.Request, data preparedResponse, returned, callbackErr error, strict *strictResponse) {
	ctx := r.Context()
	if data.operational != nil {
		logRouteFailure(r, "HTTP idempotent outcome committed with operational failure", data.operational)
	}
	if callbackErr != nil {
		logRouteFailure(r, "HTTP endpoint handler failed", callbackErr)
		writeRoutingError(w, r, InternalError.WithCause(callbackErr))
		return
	}
	// Preparation owns classification of codec/file-source failures. In particular,
	// cancellation must not mask a panic already contained by that boundary.
	// A returned error is authoritative: a later deadline never replaces it.
	if returned != nil {
		// A stop handler staged the removal of the impersonation cookie: it goes out
		// only with the ended-actor-session error; any other error drops it.
		if browserState(ctx).clearingStaged() && callback.ErrorIs(returned, session.ActorSessionEnded) {
			if strict != nil {
				strict.credentials.stageRemoval(ctx)
			} else if err := publishBrowserSession(ctx, w, stdhttp.StatusUnauthorized); err != nil {
				logRouteFailure(r, "HTTP session cookie removal failed", err)
			}
		}
		writeRoutingError(w, r, returned)
		return
	}
	// The handler succeeded and its response is prepared. A deadline that
	// expired afterwards does not turn completed work into a timeout, but a
	// browser-session credential is never published after the request ended.
	// Wrappers outside the router now deliver it unless the client left.
	completeRoute(ctx)
	// Last check before a prepared credential is published: one check narrows the
	// window after encoding, as the browser-session cookie does at publication.
	if t.credentials {
		if err := ctx.Err(); err != nil {
			writeRoutingError(w, r, Unavailable.WithCause(err))
			return
		}
	}
	if strict != nil {
		cookies := &strict.credentials
		cookies.request = r
		if err := cookies.stage(ctx, t.clearsRefreshCookie); err != nil {
			writeRoutingError(w, r, err)
			return
		}
	} else if err := t.publishCookies(ctx, w, data); err != nil {
		writeRoutingError(w, r, err)
		return
	}
	if err := writePreparedResponse(w, r, data, t.responseKind, t.responseStatus, strict); err != nil {
		// The response is committed, so no error document can replace it. The
		// failure still reaches the request observation as a redacted diagnostic.
		recordRequestDiagnostic(r.Context(), errordiag.Describe(err))
		logRouteFailure(r, "HTTP endpoint response failed", err)
		panic(stdhttp.ErrAbortHandler)
	}
}

func (t endpointTransport) publishCookies(ctx context.Context, w stdhttp.ResponseWriter, data preparedResponse) error {
	if err := publishBrowserSession(ctx, w, data.statusOr(t.responseStatus)); err != nil {
		return authenticationError(err)
	}
	if data.setCookie != "" {
		w.Header().Add("Set-Cookie", data.setCookie)
	}
	if t.clearsRefreshCookie {
		clear, err := t.cookie.clear()
		if err != nil {
			return InternalError.WithCause(err)
		}
		w.Header().Add("Set-Cookie", clear)
	}
	return nil
}
