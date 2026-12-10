package challenge

import (
	"context"
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/model"
)

type unconfirmedChallengeBackend struct {
	fakeBackend
	err error
}

func (b *unconfirmedChallengeBackend) Revoke(context.Context, Address, model.Identity) (bool, error) {
	return true, b.err
}
func (b *unconfirmedChallengeBackend) Prune(context.Context, Address, int) (uint64, error) {
	return 2, b.err
}

// Challenge Flow wrappers must drop a backend's removal flag or count when the
// returned error does not confirm an outer commit.
func TestChallengeWrapperDropsUnconfirmedRemovalReports(t *testing.T) {
	m := member{ID: 1, Email: "one@example.test", Enabled: true}
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"plain error", errors.New("unconfirmed challenge failure")},
		{"commit unknown", database.NewError("commit", database.CommitUnknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := setup(t, &unconfirmedChallengeBackend{err: tc.cause}, &m)
			if removed, err := flow.Revoke(t.Context(), m.reference()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Revoke = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := flow.Prune(t.Context(), 10); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("Prune = %d, %v, want 0 and %v", count, err, tc.cause)
			}
		})
	}
}
