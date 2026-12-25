package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// credentialResponse shares the explicit disclosure boundary for opaque auth
// results. Only a framework adapter can opt into secure POST/no-store handling.
func credentialResponse[T, W any](status int, wire contract.JSON[W], validate func() error, prepare func(context.Context, T) (W, error)) Response[T] {
	descriptor := credentialResponseJSON[T, W]{wire: wire, validate: validate, prepare: prepare}
	return Response[T]{prepare: prepareJSONResponse[T], kind: payloadJSON, status: status, credentials: true, validateJSON: func() error { return validateCredentialResponse(descriptor) }, schema: func() (contract.Schema, error) { return describeCredentialResponse(descriptor) }, describe: schemaPayloadInfo("application/json", func() (contract.Schema, error) { return describeCredentialResponse(descriptor) }), encodeJSON: func(ctx context.Context, result T, limits contract.JSONLimits) ([]byte, error) {
		return encodeCredentialResponse(descriptor, ctx, result, limits)
	}}
}

type credentialResponseJSON[T, W any] struct {
	wire     contract.JSON[W]
	validate func() error
	prepare  func(context.Context, T) (W, error)
}

func validateCredentialResponse[T, W any](d credentialResponseJSON[T, W]) error {
	if d.prepare == nil {
		return safeerror.NewFault(fault.Invalid, "credential response requires a preparation callback")
	}
	if d.validate != nil {
		if err := d.validate(); err != nil {
			return err
		}
	}
	return d.wire.Validate()
}
func describeCredentialResponse[T, W any](d credentialResponseJSON[T, W]) (contract.Schema, error) {
	if err := validateCredentialResponse(d); err != nil {
		return contract.Schema{}, err
	}
	return d.wire.Description()
}
func encodeCredentialResponse[T, W any](d credentialResponseJSON[T, W], ctx context.Context, result T, limits contract.JSONLimits) ([]byte, error) {
	if err := validateCredentialResponse(d); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "credential delivery requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var payload W
	err := callback.Isolated("prepare credential response", func() error {
		var err error
		payload, err = d.prepare(ctx, result)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.wire.Encode(ctx, payload, limits)
}
func credentialClockValid(source clock.Clock) error {
	if nilvalue.Is(source) {
		return safeerror.NewFault(fault.Invalid, "credential response requires a clock")
	}
	return nil
}
func credentialTime(source clock.Clock) (temporal.DateTime, error) {
	now, err := temporal.NewDateTime(source.Now())
	if err != nil || now.IsZero() {
		return temporal.DateTime{}, safeerror.NewFault(fault.Invalid, "credential delivery clock is invalid")
	}
	return now, nil
}
