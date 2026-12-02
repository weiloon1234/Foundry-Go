package http

import (
	"context"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// PlainAdmission decodes and validates declared HTTP headers before upgrading.
// Admit returns an application-owned identity for this connection's handler.
type PlainAdmission[H, Identity any] struct {
	// Headers declares the request headers decoded into H. Use EmptyQuery with NoQuery for none.
	// A zero descriptor fails registration. Malformed header values receive HTTP 400.
	Headers Query[H]
	// HeaderRules checks the decoded headers before Admit. A nil or empty slice skips
	// these checks. A rule violation refuses the upgrade with HTTP 422.
	HeaderRules []validation.Rule[H]
	// Admit returns the handler's identity or refuses the upgrade with an HTTP error.
	// A nil callback fails registration. A declared error uses its declared status.
	Admit func(context.Context, H) (Identity, error)
}

type plainAdmit func(*stdhttp.Request) (func(*plainsocket.Peer), plainsocket.Refusal, error)

func (a PlainAdmission[H, Identity]) compile(limits EndpointLimits) (func(*stdhttp.Request) (Identity, plainsocket.Refusal, error), error) {
	if a.Admit == nil {
		return nil, safeerror.NewFault(fault.Invalid, "PlainAdmission requires Admit")
	}
	if err := ValidateQueryDescriptor(a.Headers); err != nil {
		return nil, err
	}
	if len(a.Headers.indexes) != 0 {
		return nil, safeerror.NewFault(fault.Invalid, "PlainAdmission.Headers accepts only request headers")
	}
	if err := validateRequestHeaderDeclarations(a.Headers, limits.Headers); err != nil {
		return nil, err
	}
	var rule validation.Rule[H]
	hasRules := len(a.HeaderRules) != 0
	if hasRules {
		rule = headerRule(func(v H) H { return v }, a.HeaderRules)
		if err := validation.ValidateRule(rule); err != nil {
			return nil, err
		}
	}
	return func(r *stdhttp.Request) (Identity, plainsocket.Refusal, error) {
		ctx := r.Context()
		var id Identity
		var returned error
		reason := plainsocket.InvalidRequest
		failure := callback.Isolated("plain WebSocket HTTP admission", func() error {
			values, err := readRequestHeaders(ctx, r.Header, a.Headers.headerIndexes, a.Headers.headerFields, limits.Headers)
			var input H
			if err == nil {
				input, err = decodeRequestHeaders(a.Headers, ctx, values, input)
			}
			if err != nil {
				returned = endpointInputError(ctx, "headers", err)
				return nil
			}
			if hasRules {
				if err := validation.Check(rule, ctx, input, limits.Validation); err != nil {
					returned = endpointValidationError(ctx, err)
					return nil
				}
			}
			reason = plainsocket.Unavailable
			returned = requestHook(ctx, "plain WebSocket verifier", func() error {
				reason = plainsocket.Admission
				var err error
				id, err = a.Admit(ctx, input)
				if err == nil {
					reason = plainsocket.Unavailable
				}
				return err
			})
			return nil
		})
		if failure != nil {
			returned = InternalError.WithCause(failure)
		}
		return id, reason, returned
	}, nil
}
