// Package errordiag builds redacted failure diagnostics for logs and reporters.
// It records dynamic type names, framework fault notes, the codes of application
// faults and framework-owned attributes; it never calls Error or formats
// application errors, fault messages or payloads.
package errordiag

import (
	"errors"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkadapter"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	maxTypes      = 16
	maxFaults     = 8
	maxAttributes = 16
)

// Seal authorizes framework diagnostic attributes. Its zero value is invalid.
type Seal struct{ diagnostic *sentinel }

type sentinel struct{ live byte }

var diagnosticCapability = sentinel{live: 1}

func grant() Seal { return Seal{diagnostic: &diagnosticCapability} }

// Valid reports whether the capability was issued by this package.
func (s Seal) Valid() bool { return s.diagnostic == &diagnosticCapability }

// Provider contributes redaction-safe attributes only after concrete framework
// ownership is established. The method signature alone does not prove ownership.
type Provider interface {
	FoundryDiagnostic(Seal) []fault.Attribute
}

// Describe summarizes err within errorgraph's bounds. Custom Unwrap methods and
// attribute providers run in an isolated callback; a failing method yields a
// truncated summary.
func Describe(err error) fault.Diagnostic {
	if err == nil {
		return fault.Diagnostic{}
	}
	var diagnostic fault.Diagnostic
	seen := make(map[safeerror.DiagnosticID]bool)
	attributes := make(map[error]bool)
	faults := make(map[*fault.Error]bool)
	failed := callback.Isolated("error diagnostic", func() error {
		complete := errorgraph.Walk(err, func(current error) bool {
			record(&diagnostic, current, seen, attributes, faults)
			return true
		})
		if !complete {
			diagnostic.Truncated = true
		}
		return nil
	})
	if failed != nil {
		diagnostic.Truncated = true
	}
	return diagnostic
}

// record adds one error of the graph. faults holds every *fault.Error that is already recorded, so the
// framework's own fault, whose note comes from the wrapper around it, does not count twice.
func record(d *fault.Diagnostic, err error, seen map[safeerror.DiagnosticID]bool, attributes map[error]bool, faults map[*fault.Error]bool) {
	// Behind a driver call the graph holds views. The error of a view has the type, the note and the attributes.
	err = safeerror.Concrete(err)
	if len(d.Types) < maxTypes {
		d.Types = append(d.Types, reflect.TypeOf(err).String())
	} else {
		d.Truncated = true
	}
	if note, frames, ok := safeerror.FaultDiagnostic(err); ok {
		for _, owned := range [...]error{err, errors.Unwrap(err)} {
			if failure, ok := owned.(*fault.Error); ok {
				faults[failure] = true
			}
		}
		if !seen[safeerror.FaultDiagnosticID(err)] {
			seen[safeerror.FaultDiagnosticID(err)] = true
			recordFault(d, note)
			if len(d.Frames) == 0 {
				d.Frames = frames
			}
		}
	}
	if source := safeerror.AttributeSource(err); source != nil && !attributes[source] {
		attributes[source] = true
		for _, attribute := range safeerror.Attributes(err) {
			recordAttribute(d, attribute)
		}
	}
	switch current := err.(type) {
	case fault.Code:
		recordCode(d, current)
	case *fault.Error:
		// Only the framework's own recovery reports a panic, and its wrapper carries the note.
		// An application's fault with that code is left out.
		if current != nil && !faults[current] && current.Code() != fault.Panicked {
			faults[current] = true
			recordCode(d, current.Code())
		}
	case Provider:
		if !frameworkadapter.IsFrameworkType(current) {
			return
		}
		if reflect.TypeOf(current).Comparable() {
			if attributes[err] {
				return
			}
			attributes[err] = true
		}
		for _, attribute := range current.FoundryDiagnostic(grant()) {
			recordAttribute(d, attribute)
		}
	}
}

// recordCode records a classification that an application chose. Its message
// stays private, and so does a code that is not one of the framework's.
func recordCode(d *fault.Diagnostic, code fault.Code) {
	switch code {
	case fault.Invalid, fault.Duplicate, fault.Missing, fault.Cycle, fault.Closed, fault.Conflict, fault.Internal, fault.Panicked, fault.Timeout, fault.Overloaded:
		recordFault(d, fault.Note{Code: code, Message: string(code)})
	}
}

func recordFault(d *fault.Diagnostic, note fault.Note) {
	if len(d.Faults) == maxFaults {
		d.Truncated = true
		return
	}
	d.Faults = append(d.Faults, note)
}

func recordAttribute(d *fault.Diagnostic, attribute fault.Attribute) {
	if len(d.Attributes) == maxAttributes {
		d.Truncated = true
		return
	}
	d.Attributes = append(d.Attributes, attribute)
}
