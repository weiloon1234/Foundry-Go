package mfa

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	lockoutmemory "github.com/weiloon1234/Foundry-Go/auth/lockout/memory"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/value"
)

type unconfirmedPruneBackend struct {
	Backend
	err error
}

func (b *unconfirmedPruneBackend) Prune(context.Context, Address, int) (uint64, error) {
	return 2, b.err
}

// MFA Factors.Prune must drop a backend's prune count when the returned error
// does not confirm an outer commit.
func TestMFAWrapperDropsUnconfirmedPruneCount(t *testing.T) {
	key, err := encryption.GenerateKey("test")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := encryption.NewKeyring(key.ID(), key)
	if err != nil {
		t.Fatal(err)
	}
	namespace := keyspace.Namespace{Application: "mfa-outcome-tests", Environment: "test"}
	source := testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	memory, err := lockoutmemory.New(16, source)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := lockout.NewStore(memory, lockout.DefaultConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	throttle, err := lockout.Define("mfa.outcome.subjects", keyspace.SignedKeys[int64](), lockout.DefaultPolicy()).Bind(attempts)
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("factor.subjects", factorSubject{}.reference(), func(context.Context, int64) (value.Optional[factorSubject], error) {
		return value.Set(factorSubject{ID: 7}), nil
	}, func(context.Context, factorSubject) (bool, error) { return true, nil })

	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"plain error", errors.New("unconfirmed prune failure")},
		{"commit unknown", database.NewError("commit", database.CommitUnknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewStore(&unconfirmedPruneBackend{err: tc.cause}, keys, DefaultConfig(namespace, "Foundry"))
			if err != nil {
				t.Fatal(err)
			}
			factors, err := New(store, provider, Model[factorSubject, int64]{
				Lock: func(context.Context, *database.Tx, int64) (value.Optional[factorSubject], error) {
					return value.Set(factorSubject{ID: 7}), nil
				},
				Enabled:      func(factorSubject) bool { return false },
				SetEnabled:   func(_ context.Context, _ *database.Tx, m factorSubject, _ bool) (factorSubject, error) { return m, nil },
				AccountLabel: func(factorSubject) (string, error) { return "member@example.test", nil },
				CanDisable:   func(context.Context, factorSubject) (bool, error) { return true, nil },
				Invalidate:   func(context.Context, *database.Tx, factorSubject) error { return nil },
			}, throttle)
			if err != nil {
				t.Fatal(err)
			}
			if count, err := factors.Prune(t.Context(), 10); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("Prune = %d, %v, want 0 and %v", count, err, tc.cause)
			}
		})
	}
}
