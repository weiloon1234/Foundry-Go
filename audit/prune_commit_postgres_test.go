package audit_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/audit"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Scope.PruneBefore counts a batch once its commit is confirmed. A batch whose
// transaction commits and then returns an error is already removed from the
// table, so its rows are reported with the error; a rolled-back batch is not.
// The batch step is the scope's own prune step wrapped to fail at the chosen
// point (export_test.go exposes the real batch loop to this test package).
func TestAuditScopePruneCountsBatchCommittedBeforeLaterFailure(t *testing.T) {
	const entries, batch = 5, 2
	cases := []struct {
		name        string
		failedBatch int
		afterCommit bool // the failure comes after the commit; otherwise the batch rolls back
		wantRemoved int64
		wantLeft    int64
	}{
		{"batch commits then an after-commit callback fails", 2, true, 2 * batch, entries - 2*batch},
		{"batch rolls back after its delete", 2, false, batch, entries - batch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, namespace, within := auditSchema(t, len(audit.Migrations()))
			recorder := newRecorder(t)
			scope, err := audit.NewScope(db, namespace, recorder)
			if err != nil {
				t.Fatal(err)
			}
			action := audit.Define[approved]("record.pruned", 1)
			ctx := t.Context()
			if err := within(ctx, func(tx *database.Tx) error {
				for range entries {
					if _, err := action.Record(ctx, tx, recorder, approved{Labels: []string{}}); err != nil {
						return err
					}
				}
				// Fixture age setup only, in this owned schema.
				_, err := tx.Exec(ctx, `UPDATE foundry_audit SET created_at = '2000-01-01T00:00:00Z'::timestamptz WHERE area = 'test.audit'`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			now, err := temporal.NewDateTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			cutoff, err := scope.RetentionCutoff(now)
			if err != nil {
				t.Fatal(err)
			}

			cause := errors.New("late failure")
			batches := 0
			removed, err := scope.PruneWithStep(ctx, batch, func(tx *database.Tx, r *audit.Recorder) (int64, error) {
				batches++
				n, err := r.PruneBefore(ctx, tx, cutoff, batch)
				if err != nil || batches != tc.failedBatch {
					return n, err
				}
				if tc.afterCommit {
					return n, tx.AfterCommit(func(context.Context) error { return cause })
				}
				return n, cause
			})
			if err == nil || !errors.Is(err, cause) {
				t.Fatalf("PruneWithStep error = %v, want the late failure", err)
			}
			if tc.afterCommit && !errors.Is(err, database.AfterCommitFailed) {
				t.Fatalf("error = %v, want the committed after-commit failure", err)
			}
			if removed != tc.wantRemoved {
				t.Errorf("reported %d removed entries with the error, want %d: every batch whose commit was confirmed counts", removed, tc.wantRemoved)
			}
			// The reported rows are really gone from the table.
			if left, err := scope.CountBefore(ctx, now); err != nil || left != tc.wantLeft {
				t.Fatalf("entries left = %d, want %d (err %v)", left, tc.wantLeft, err)
			}
		})
	}
}
