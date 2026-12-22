package http

import (
	"context"
	"io"
	stdhttp "net/http"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// responsePrepare runs only after the handler succeeded. JSON encoding is bounded CPU
// work, so it is detached from cancellation: a deadline cannot turn a completed
// success into a timeout. Credential responses are the exception and are never
// disclosed after the request context ended. A file source opens and transfers under the live
// request context; after an expired server deadline it is detached like JSON,
// but a client that already disconnected never causes a source to open.
func responsePrepare[R any](response Response[R], ctx context.Context, input R, limits EndpointLimits) (preparedResponse, error) {
	return response.prepare(response, ctx, input, limits, nil)
}
func prepareJSONResponse[R any](r Response[R], ctx context.Context, input R, limits EndpointLimits, strict *strictResponse) (preparedResponse, error) {
	status, err := responseSelectedStatus(r, input)
	if err != nil {
		return preparedResponse{}, err
	}
	encoding := context.WithoutCancel(ctx)
	if r.credentials {
		// Credential responses deliver one-time secrets (tokens, MFA material).
		// They stay withheld once the request context ended, even after the
		// issuing handler completed; the client obtains a fresh credential.
		encoding = ctx
	}
	data, err := r.encodeJSON(encoding, input, limits.Response)
	if err != nil {
		cause := err
		if encoded, ok := safeerror.UnwrapOwned(err).(*contract.EncodeError); ok {
			cause = encoded.Unwrap()
		}
		if canceled := ctx.Err(); canceled != nil && cause == canceled {
			return preparedResponse{}, Unavailable.WithCause(err)
		}
		return preparedResponse{}, InternalError.WithCause(safeerror.WrapFailure(fault.Internal, "typed JSON response failed its contract or EndpointLimits.Response bounds", err))
	}
	prepared := preparedResponse{data: data, status: status}
	if r.refreshDelivery != nil {
		delivery, err := r.refreshDelivery(input)
		if err == nil && delivery.cookie != nil {
			prepared.setCookie, err = delivery.header()
			if err == nil && strict != nil {
				staged := delivery
				strict.credentials.refresh = &staged
				prepared.setCookie = ""
			}
		}
		if err != nil {
			return preparedResponse{}, InternalError.WithCause(safeerror.WrapFault(fault.Internal, "refresh cookie could not be prepared", err))
		}
	}
	return prepared, nil
}
func prepareFileResponse[R any](r Response[R], ctx context.Context, input R, limits EndpointLimits, strict *strictResponse) (preparedResponse, error) {
	source, release := completedContext(ctx)
	file, err := r.prepareFile(source, input, limits.Files)
	return preparedResponse{file: file, release: release}, err
}
func prepareEmptyResponse(r Response[NoContent], ctx context.Context, input NoContent, limits EndpointLimits, strict *strictResponse) (preparedResponse, error) {
	return preparedResponse{}, nil
}
func prepareEventResponse[R any](r Response[R], ctx context.Context, input R, limits EndpointLimits, strict *strictResponse) (preparedResponse, error) {
	events, err := r.prepareEvents(input, limits.Response)
	if err != nil {
		return preparedResponse{}, InternalError.WithCause(safeerror.WrapFault(fault.Internal, "event stream is invalid", err))
	}
	return preparedResponse{events: events}, nil
}
func prepareRedirectResponse(r Response[Redirect], ctx context.Context, input Redirect, limits EndpointLimits, strict *strictResponse) (preparedResponse, error) {
	location, err := r.redirectTarget(input)
	if err != nil {
		return preparedResponse{}, InternalError.WithCause(safeerror.WrapFault(fault.Internal, "redirect target is invalid", err))
	}
	return preparedResponse{location: location}, nil
}

func writePreparedResponse(w stdhttp.ResponseWriter, request *stdhttp.Request, prepared preparedResponse, kind payloadKind, status int, strict *strictResponse) error {
	if prepared.file != nil {
		return prepared.file.write(w, request, strict)
	}
	if prepared.events != nil {
		return prepared.events(w, request)
	}
	data := prepared.data
	header := w.Header()
	clearResponseRepresentation(header)
	if kind == payloadJSON {
		header.Set("Content-Type", "application/json")
		header.Set("Content-Length", strconv.Itoa(len(data)))
		header.Set("X-Content-Type-Options", "nosniff")
	} else if status == stdhttp.StatusResetContent || kind == payloadRedirect {
		header.Set("Content-Length", "0")
	}
	applyResponseHeaders(header, prepared.headers)
	if kind == payloadRedirect {
		header.Set("Location", prepared.location)
	}
	w.WriteHeader(prepared.statusOr(status))
	if request.Method == stdhttp.MethodHead || kind == payloadEmpty || kind == payloadRedirect {
		return nil
	}
	written, err := w.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return safeerror.WrapFault(fault.Internal, "typed HTTP response could not be written", err)
	}
	return nil
}
