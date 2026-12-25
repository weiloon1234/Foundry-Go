package config

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	cannotDecode  = "cannot decode configuration field"
	invalidValue  = "invalid configuration field"
	undeclaredKey = "unknown configuration field"
)

// settingFailure locates one refused setting, so that the collection that holds
// it can report the name below its own. Its texts come from declarations and from
// plain names, never from a value or from a decoder's error.
type settingFailure struct {
	problem string
	name    string
	// known is a declared setting or section that name may have meant; empty when nothing is near.
	known string
	// reason says what the setting accepts; empty when the decoder is the application's own.
	reason string
	cause  error
}

func refused(problem, name, reason string, cause error) *settingFailure {
	return &settingFailure{problem: problem, name: name, reason: reason, cause: cause}
}

// valueForSection reports a value in the place of a section.
func valueForSection(name string) *settingFailure {
	return refused(invalidValue, name, "expected a section with settings below it, not a value", nil)
}

// Error returns the failure without its source, which only report knows.
func (f *settingFailure) Error() string { return f.problem + " " + f.name }

// Unwrap returns the decoder's error, which may hold the value.
func (f *settingFailure) Unwrap() error { return f.cause }

// report names the setting, the source of its value and what to do.
func (f *settingFailure) report(source string) error {
	message := f.problem + " " + f.name + " from " + source
	if f.problem == undeclaredKey {
		message = f.problem + " " + f.name + " in " + source
	}
	if f.reason != "" {
		message += ": " + f.reason
	}
	if f.known != "" {
		message += "; did you mean " + f.known + "?"
	}
	return safeerror.WrapFault(fault.Invalid, message, f)
}

// decodeFailure keeps the place inside a named collection, whose own decoder
// reported it, and else states what the field accepts.
func decodeFailure(name, accepts string, err error) *settingFailure {
	if nested := nestedFailure(err); nested != nil {
		located := *nested
		located.name = name + "." + nested.name
		if nested.known != "" {
			located.known = name + "." + nested.known
		}
		return &located
	}
	reason := ownedReason(err)
	if reason == "" {
		reason = accepts
	}
	return refused(cannotDecode, name, reason, err)
}

// nestedFailure recognizes only the error that report made. It inspects no other
// error, because a decoder can return one of the application.
func nestedFailure(err error) *settingFailure {
	failure, ok := safeerror.UnwrapOwned(err).(*fault.Error)
	if !ok || failure == nil {
		return nil
	}
	nested, _ := failure.Unwrap().(*settingFailure)
	return nested
}

// ownedReason returns the text of a framework check, and nothing for an error of
// the application, whose text can hold the value.
func ownedReason(err error) string {
	note, _, ok := safeerror.FaultDiagnostic(err)
	if !ok {
		return ""
	}
	return note.Message
}

// acceptedText describes the text that a built-in decoder reads into V.
func acceptedText[V any]() string {
	typ := reflect.TypeFor[V]()
	if typ == reflect.TypeFor[time.Duration]() {
		return `expected a duration such as "30s"`
	}
	switch typ.Kind() {
	case reflect.Bool:
		return "expected true or false"
	case reflect.Int, reflect.Int64:
		return "expected a whole number"
	case reflect.Int8, reflect.Int16, reflect.Int32:
		limit := int64(1) << (typ.Bits() - 1)
		return "expected a whole number from " + strconv.FormatInt(-limit, 10) + " to " + strconv.FormatInt(limit-1, 10)
	case reflect.Uint, reflect.Uint64:
		return "expected a whole number of zero or more"
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return "expected a whole number from 0 to " + strconv.FormatUint(math.MaxUint64>>(64-typ.Bits()), 10)
	case reflect.Float32, reflect.Float64:
		return "expected a number"
	case reflect.Slice, reflect.Array:
		return `expected a list such as ["one", "two"] with entries of the declared type`
	case reflect.Map, reflect.Struct:
		return "expected a table with the declared names and types"
	default:
		return ""
	}
}

// maxPrintedName bounds a name that comes from a file.
const maxPrintedName = 64

// plainName reports whether a name from a file is safe to print: one short word
// of letters, digits, _ and -, as a declared setting or a named entry has.
func plainName(name string) bool {
	return name != "" && len(name) <= maxPrintedName && strings.IndexFunc(name, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-')
	}) < 0
}

// undeclared reports a key that the section does not declare. A key that is not a
// plain name can be anything, such as a pasted credential, so it is not printed.
func (s *Schema[T]) undeclared(prefix, key string) *settingFailure {
	if !plainName(key) {
		return refused(undeclaredKey, prefix+"?", "its name is not one word of at most "+strconv.Itoa(maxPrintedName)+" letters, digits, _ and -", nil)
	}
	failure := refused(undeclaredKey, prefix+key, "", nil)
	failure.known = s.nearest(prefix, key)
	return failure
}

// nearest finds the declared setting or section of one section with the smallest
// difference to key, or nothing when even that one is a different word.
func (s *Schema[T]) nearest(prefix, key string) string {
	result, best := "", max(1, len(key)/3)+1
	for _, field := range s.fields {
		rest, ok := strings.CutPrefix(field.name(), prefix)
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, ".")
		if distance := editDistance(strings.ToLower(key), name); distance < best {
			result, best = prefix+name, distance
		}
	}
	return result
}

// editDistance counts the inserted, removed, replaced and swapped neighbouring
// letters between two short names.
func editDistance(from, to string) int {
	var older, previous []int
	current := make([]int, len(to)+1)
	for j := range current {
		current[j] = j
	}
	for i := 1; i <= len(from); i++ {
		older, previous, current = previous, current, slices.Repeat([]int{i}, len(to)+1)
		for j := 1; j <= len(to); j++ {
			replaced := previous[j-1]
			if from[i-1] != to[j-1] {
				replaced++
			}
			current[j] = min(replaced, previous[j]+1, current[j-1]+1)
			if i > 1 && j > 1 && from[i-1] == to[j-2] && from[i-2] == to[j-1] {
				current[j] = min(current[j], older[j-2]+1)
			}
		}
	}
	return current[len(to)]
}
