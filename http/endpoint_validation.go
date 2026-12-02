package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// ValidateInput adds request rules in declaration order, including comparisons
// across parameter sources. It returns an independent endpoint. Rules execute
// after decoding, preparation and request authorization, before the handler;
// they must not mutate input values.
func ValidateInput[P, Q, B, R any](e Endpoint[P, Q, B, R], rules ...validation.Rule[Input[P, Q, B]]) Endpoint[P, Q, B, R] {
	rule := validation.All(rules...)
	if e.validation != nil {
		rule = validation.All(*e.validation, rule)
	}
	e.validation = &rule
	return e
}

// ValidatePath adds rules for the concrete path value. Diagnostics and
// metadata retain the path source prefix, including declared nested fields.
func ValidatePath[P, Q, B, R any](e Endpoint[P, Q, B, R], rules ...validation.Rule[P]) Endpoint[P, Q, B, R] {
	field := validation.DefineField("path", func(input Input[P, Q, B]) P { return input.Path })
	return ValidateInput(e, validation.Rules(field, rules...))
}

// ValidateQuery adds rules for the concrete query value.
func ValidateQuery[P, Q, B, R any](e Endpoint[P, Q, B, R], rules ...validation.Rule[Q]) Endpoint[P, Q, B, R] {
	field := validation.DefineField("query", func(input Input[P, Q, B]) Q { return input.Query })
	return ValidateInput(e, validation.Rules(field, rules...))
}

// ValidateHeaders applies rules to the same concrete Q under the headers
// validation location. Field rules use canonical declared header names.
// Preparation and authorization retain the ordinary endpoint lifecycle.
// Example: endpoint = ValidateHeaders(endpoint, headerRules)
func ValidateHeaders[P, Q, B, R any](e Endpoint[P, Q, B, R], rules ...validation.Rule[Q]) Endpoint[P, Q, B, R] {
	return ValidateInput(e, headerRule(func(input Input[P, Q, B]) Q { return input.Query }, rules))
}

func headerRule[T, H any](selectHeaders func(T) H, rules []validation.Rule[H]) validation.Rule[T] {
	return validation.Rules(validation.DefineField("headers", selectHeaders), rules...)
}

// ValidateBody adds rules for the decoded body. Use generated field
// declarations and Optional/Nullable rules to retain wire names and presence.
func ValidateBody[P, Q, B, R any](e Endpoint[P, Q, B, R], rules ...validation.Rule[B]) Endpoint[P, Q, B, R] {
	field := validation.DefineField("body", func(input Input[P, Q, B]) B { return input.Body })
	return ValidateInput(e, validation.Rules(field, rules...))
}

// Validation runs after decoding: an expired deadline is the server's own
// budget (503). Infrastructure failures are internal and reach WriteError.
func endpointValidationError(ctx context.Context, err error) error {
	if canceled := ctx.Err(); canceled != nil && err == canceled {
		return Unavailable.WithCause(err)
	}
	switch safeerror.UnwrapOwned(err).(type) {
	case *validation.Errors:
		return err
	case *validation.LimitError:
		return BadRequest.WithCause(err)
	default:
		return InternalError.WithCause(err)
	}
}
