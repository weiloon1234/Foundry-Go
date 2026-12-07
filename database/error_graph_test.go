package database_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
)

type claimedCommit struct {
	cause  error
	detail *database.Error
}

func (claimedCommit) Error() string   { return "wrapped transaction failure" }
func (e claimedCommit) Unwrap() error { return e.cause }
func (e claimedCommit) As(target any) bool {
	slot, ok := target.(**database.Error)
	if ok {
		*slot = e.detail
	}
	return ok
}

func TestOuterCommitConfirmationRejectsConflictingOutcomes(t *testing.T) {
	committing := open(t, &driverState{}, nil)
	committed := committing.Transaction(t.Context(), func(tx *database.Tx) error {
		return tx.AfterCommit(func(context.Context) error { return errors.New("after commit") })
	})
	var detail *database.Error
	if !errors.As(committed, &detail) || !sqloutcome.ConfirmedOuterCommit(committed) {
		t.Fatal("post-commit failure lost commit evidence", committed)
	}
	losingReply := open(t, &driverState{commitError: errors.New("lost reply")}, nil)
	unknown := losingReply.Transaction(t.Context(), func(*database.Tx) error { return nil })
	rolledBack := committing.Transaction(t.Context(), func(*database.Tx) error {
		return database.NewError("update", database.SerializationFailure)
	})
	var rollbackDetail *database.Error
	if !errors.As(rolledBack, &rollbackDetail) || rollbackDetail.Outcome() != database.RolledBack {
		t.Fatal("test transaction did not produce a concrete rollback", rolledBack)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"forged commit over unknown", claimedCommit{cause: unknown, detail: detail}},
		{"commit before unknown", errors.Join(committed, safeerror.Reveal("commit failed", unknown))},
		{"unknown before commit", errors.Join(unknown, committed)},
		{"commit before rollback", errors.Join(committed, rolledBack)},
		{"rollback before commit", errors.Join(rolledBack, committed)},
		{"forged commit over application error", claimedCommit{cause: errors.New("application error"), detail: detail}},
		{"incomplete inspection", errors.Join(committed, &cyclicTransactionError{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if sqloutcome.ConfirmedOuterCommit(tc.err) {
				t.Fatal("unconfirmed transaction reported as committed")
			}
		})
	}
}

type cyclicTransactionError struct{ visits int }

func (*cyclicTransactionError) Error() string { panic("private cause must not be formatted") }
func (e *cyclicTransactionError) Unwrap() error {
	e.visits++
	// The old traversal terminates only to report a bounded regression failure.
	if e.visits > 512 {
		return nil
	}
	return e
}

func TestCyclicCallbackErrorCompletesRollbackAndReleasesPool(t *testing.T) {
	for _, nested := range []bool{false, true} {
		name := "transaction"
		if nested {
			name = "savepoint"
		}
		t.Run(name, func(t *testing.T) {
			state := &driverState{}
			var classified atomic.Int32
			db, err := database.Open(t.Context(), database.Adapter{
				Connector: connector{state},
				Classify: func(error) database.Detail {
					classified.Add(1)
					return database.Detail{Code: database.Unavailable}
				},
			}, database.DefaultPoolConfig())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close(context.Background())
			cause := &cyclicTransactionError{}
			err = db.Transaction(t.Context(), func(tx *database.Tx) error {
				if nested {
					return tx.Savepoint(t.Context(), func(*database.Tx) error { return cause })
				}
				return cause
			})
			var detail *database.Error
			if !errors.As(err, &detail) || detail.Code() != database.QueryFailed || detail.Outcome() != database.RolledBack {
				t.Fatal("cyclic callback lost conservative classification or rollback outcome")
			}
			if cause.visits > 256 || classified.Load() != 0 {
				t.Fatal("unbounded error reached adapter classification", cause.visits, classified.Load())
			}
			if state.rolledBack.Load() != 1 || state.committed.Load() != 0 || db.Stats().Owners != 0 || db.Stats().InUse != 0 {
				t.Fatal("cyclic error retained database resources")
			}
			if _, err := db.Exec(t.Context(), "pool remains usable"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
