package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// RejectBody returns the 422 answer for a value that passed the endpoint's rules
// and that the domain then refused, such as an email address that is already
// stored. The answer has one issue at the path of field, for example
// /body/email, with the label of the field, spec.ID as its code and the message
// of rejection, as if a rule had refused the value. The message of
// validation.RejectWith is in the language of the request; the text of spec and of
// validation.Reject is the same in every language. Return it from the handler or the
// preparation callback.
//
// The zero Rejection accepts input and refuses nothing, so passing it is an
// internal error. For a value inside a list or a nested object, or for several
// values at once, return the error of validation.Check for a validation.Hook below
// validation.DefineField("body", ...); the validation guide shows it.
//
// Example: RejectBody(ctx, fields.Email, emailTaken, validation.Reject(""))
func RejectBody[B, V any](ctx context.Context, field validation.Field[B, V], spec validation.Spec, rejection validation.Rejection) error {
	body := validation.DefineField("body", func(input B) B { return input })
	rule := validation.Rules(body, validation.Rules(field, validation.Dynamic(spec, func(context.Context, V) (validation.Rejection, error) {
		return rejection, nil
	})))
	if err := validation.Check(rule, ctx, *new(B), validation.DefaultLimits()); err != nil {
		return err
	}
	return InternalError.WithCause(safeerror.NewFault(fault.Invalid, "RejectBody received the zero validation.Rejection; pass validation.Reject or validation.RejectWith"))
}
