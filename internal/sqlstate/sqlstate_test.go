package sqlstate

import (
	"regexp"
	"testing"
)

func TestConditionNamesOnlyPublishedErrors(t *testing.T) {
	for state, want := range map[string]string{
		"42P07": "duplicate_table", "42P01": "undefined_table", "42703": "undefined_column", "23505": "unique_violation",
		"55P03": "lock_not_available", "57014": "query_canceled", "P0001": "raise_exception", "XX000": "internal_error",
		"": "", "00000": "", "01000": "", "02000": "", "42p07": "", "42P0": "", "42P07 ": "", "table": "", "HUNT2": "",
	} {
		if got := Condition(state); got != want {
			t.Errorf("Condition(%q) = %q, want %q", state, got, want)
		}
	}
}

func TestConditionsAreConstantsThatAreSafeToShow(t *testing.T) {
	state, name := regexp.MustCompile(`^[0-9A-Z]{5}$`), regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for code, condition := range conditions {
		if !state.MatchString(code) || !name.MatchString(condition) {
			t.Errorf("invalid row %q %q", code, condition)
		}
	}
}
