package http

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// ErrorAnswer is the sealed set of public failures a domain cause can be
// translated to: a built-in ErrorCode or an ErrorDeclaration. A
// DetailedErrorDeclaration needs a payload and is not an ErrorAnswer.
// Example: AnswerWith(NotFound, database.NotFound).
type ErrorAnswer interface{ errorAnswer() answeredError }

type answeredError struct {
	code        ErrorCode
	declaration ErrorDeclaration
	declared    bool
}

func (c ErrorCode) errorAnswer() answeredError { return answeredError{code: c} }

func (d ErrorDeclaration) errorAnswer() answeredError {
	return answeredError{code: d.definition.Code, declaration: d, declared: true}
}

func (a answeredError) withCause(cause error) error {
	if a.declared {
		return a.declaration.WithCause(cause)
	}
	return a.code.WithCause(cause)
}

// ErrorTranslation answers one or more domain causes with one public failure.
// Example: AnswerWith(Conflict, database.UniqueViolation).
type ErrorTranslation struct {
	answer   answeredError
	answered bool
	causes   []error
}

// AnswerWith declares that an error matching any of the causes, in the order
// given, answers as answer. The answer must have a 4xx status and at least one
// distinct cause is required; TranslateErrors reports violations where the
// endpoint is validated or registered.
// Example: AnswerWith(NotFound, database.NotFound).
func AnswerWith(answer ErrorAnswer, causes ...error) ErrorTranslation {
	translation := ErrorTranslation{causes: slices.Clone(causes)}
	if nilvalue.Is(answer) {
		return translation
	}
	translation.answer, translation.answered = answer.errorAnswer(), true
	return translation
}

// TranslateErrors maps domain failures returned by the handler, the preparation
// callback or the opening of a Download, Inline or StreamFrom source to public
// errors, and publishes the answering ErrorDeclarations with the endpoint. The
// producer of an event stream runs after the response has started and is not
// translated. Errors that already classify (declared HTTP errors, validation,
// authentication, authorization, cancellation and overload) are never replaced,
// and request authorization callbacks are never translated. Causes are tested in
// declaration order with bounded inspection; the answer retains the original
// error as its cause. An error carrying database.CommitUnknown or
// database.AfterCommitFailed stays internal unless the matched cause is that
// code itself, because the write may be, or is, committed.
// Example: TranslateErrors(AnswerWith(NotFound, database.NotFound)).
func TranslateErrors(translations ...ErrorTranslation) EndpointOption {
	if len(translations) == 0 {
		return InvalidEndpointOption(safeerror.NewFault(fault.Invalid, "TranslateErrors requires at least one AnswerWith"))
	}
	return endpointOptionValue{kind: optionTranslations, translations: slices.Clone(translations)}
}

func appendTranslations(current, added []ErrorTranslation) []ErrorTranslation {
	return append(slices.Clone(current), added...)
}

// validateErrorTranslations refuses declarations that could never answer as
// written. Positions are one-based, in declaration order.
func validateErrorTranslations(translations []ErrorTranslation) error {
	refuse := func(kind fault.Code, message string) error {
		return safeerror.NewFault(kind, "error translation: "+message)
	}
	var seen []error
	for i, translation := range translations {
		if !translation.answered {
			return refuse(fault.Invalid, "answer "+strconv.Itoa(i+1)+" is missing")
		}
		answer := translation.answer
		name := fmt.Sprintf("answer %q", string(answer.code))
		var definition ErrorDefinition
		if answer.declared {
			var err error
			if definition, err = answer.declaration.Description(); err != nil {
				return safeerror.Prefix("error translation "+name, err)
			}
		} else {
			var known bool
			if definition, known = answer.code.definition(); !known {
				return refuse(fault.Invalid, name+" is not a built-in code; declare it with DefineError")
			}
		}
		if definition.Status >= 500 {
			return refuse(fault.Invalid, name+" has status "+strconv.Itoa(definition.Status)+"; translations answer 4xx only")
		}
		if len(translation.causes) == 0 {
			return refuse(fault.Invalid, name+" has no causes")
		}
		for j, cause := range translation.causes {
			position := "cause " + strconv.Itoa(j+1) + " of " + name
			if missingCause(cause) {
				return refuse(fault.Invalid, position+" is nil")
			}
			if len(seen) >= contractmeta.MaxDeclarations {
				return refuse(fault.Invalid, position+" exceeds the declaration limit")
			}
			if slices.ContainsFunc(seen, func(previous error) bool { return sameCause(previous, cause) }) {
				return refuse(fault.Duplicate, position+" is already translated")
			}
			seen = append(seen, cause)
		}
	}
	return nil
}

func missingCause(cause error) bool {
	if cause == nil {
		return true
	}
	value := reflect.ValueOf(cause)
	return value.Kind() == reflect.Pointer && value.IsNil()
}

// sameCause compares without panicking on an uncomparable dynamic value.
func sameCause(left, right error) bool {
	return reflect.ValueOf(left).Comparable() && reflect.ValueOf(right).Comparable() && left == right
}

// untranslatedError carries a binding callback's failure through a handler
// transport. Binding also runs resource authorization, whose failures no
// translation may answer.
type untranslatedError struct{ error }

// Unwrap returns the binding failure.
func (e untranslatedError) Unwrap() error { return e.error }

func untranslated(err error) error { return untranslatedError{err} }

// translateError answers an unclassified domain error. Every other error,
// including one whose inspection is incomplete or fails, is returned unchanged
// for ordinary classification.
func translateError(translations []ErrorTranslation, err error) error {
	if marked, ok := err.(untranslatedError); ok {
		return marked.error
	}
	if len(translations) == 0 || err == nil {
		return err
	}
	result := err
	// Custom Is/As/Unwrap methods are application code. A failure here leaves
	// err for the ordinary classification, which contains it again.
	if failed := callback.Isolated("HTTP error translation", func() error {
		if _, found, complete := transportErrorAs[untranslatedError](err); found || !complete {
			return nil
		}
		if _, found, complete := transportErrorAs[classifiedError](err); found || !complete {
			return nil
		}
		if _, found, complete := transportErrorAs[*validation.Errors](err); found || !complete {
			return nil
		}
		if _, found := authenticationCode(err); found {
			return nil
		}
		for _, translation := range translations {
			for _, cause := range translation.causes {
				matched := false
				complete := walkTransportErrors(err, func(current error) bool {
					matched = errorgraph.Matches(current, cause)
					return !matched
				})
				if !complete {
					return nil
				}
				if !matched {
					continue
				}
				// A write that committed, or may have, must not read as a definite rejection.
				for _, outcome := range []database.Code{database.CommitUnknown, database.AfterCommitFailed} {
					if !sameCause(cause, outcome) && transportErrorIs(err, outcome) {
						return nil
					}
				}
				result = translation.answer.withCause(err)
				return nil
			}
		}
		return nil
	}); failed != nil {
		return err
	}
	return result
}

// declaredErrors is the endpoint's published error list: its Errors declarations
// followed by each translated ErrorDeclaration not already listed.
//
// It is a function because every endpoint type compiles the methods it embeds.
func declaredErrors(errors []errorDeclaration, translations []ErrorTranslation) []errorDeclaration {
	if len(translations) == 0 {
		return errors
	}
	result := slices.Clone(errors)
	for _, translation := range translations {
		if !translation.answer.declared {
			continue
		}
		definition := translation.answer.declaration.definition
		if slices.ContainsFunc(result, func(listed errorDeclaration) bool {
			return listed.details == nil && listed.definition == definition
		}) {
			continue
		}
		result = append(result, translation.answer.declaration.errorDeclarationOption())
	}
	return result
}
