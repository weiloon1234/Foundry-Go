package ormauth

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
)

type panickingError struct{}

func (panickingError) Error() string   { return "hook failed" }
func (panickingError) Is(error) bool   { panic("matching method failed") }
func (panickingError) Unwrap() []error { return []error{database.NotFound} }

func TestLostRehashIsOnlyADefiniteMissingRow(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{"missing row", database.NotFound, true},
		{"wrapped missing row", fmt.Errorf("update: %w", database.NotFound), true},
		{"unknown commit", errors.Join(database.CommitUnknown, database.NotFound), false},
		{"after commit", errors.Join(database.AfterCommitFailed, database.NotFound), false},
		{"cancelled", context.Canceled, false},
		{"failed inspection", panickingError{}, false},
	} {
		if got := lostRehash(test.err); got != test.want {
			t.Errorf("%s: lost = %v, want %v", test.name, got, test.want)
		}
	}
}
