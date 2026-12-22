package notifications

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	store "github.com/weiloon1234/Foundry-Go/internal/notificationstore"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// inboxBatch bounds the records one bulk inbox transaction changes.
const inboxBatch = 500

// MarkAllRead marks every unread record of the current recipient read in
// bounded transactions, oldest first, and returns the number changed. Records
// that were already read keep their first read instant. A failed batch leaves
// earlier committed batches in place. On an error the count covers the batches
// whose commit the returned error confirms: a batch that committed and then
// failed in its connection release or an after-commit callback is counted; a
// rolled-back batch, an unknown commit outcome, or an error that cannot be
// inspected completely is not. The count is never higher than the rows changed.
func (i Inbox[M, K]) MarkAllRead(ctx context.Context) (int, error) {
	ctx, release, err := i.manager.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	subject, err := i.subject(ctx)
	if err != nil {
		return 0, err
	}
	f := store.Inboxes
	total := 0
	for {
		empty := false
		changed := 0
		err := i.manager.within(ctx, func(tx *database.Tx) error {
			rows, err := orm.All(ctx, tx, i.rows(subject).Where(orm.IsNull(f.ReadAt)).OrderBy(orm.Asc(f.CreatedAt), orm.Asc(f.ID)).Limit(inboxBatch))
			if err != nil {
				return err
			}
			empty = len(rows) == 0
			if empty {
				return nil
			}
			ids := make([]model.ID[store.Inbox], len(rows))
			for index, row := range rows {
				ids[index] = row.ID
			}
			now, err := i.manager.now()
			if err != nil {
				return err
			}
			updated, err := orm.UpdateEach(ctx, tx, i.rows(subject).Where(orm.In(f.ID, ids...), orm.IsNull(f.ReadAt)), len(ids), func(context.Context, *database.Tx, store.Inbox) ([]orm.Assignment[store.Inbox], error) {
				return []orm.Assignment[store.Inbox]{orm.Set(store.Inboxes.ReadAt, now)}, nil
			})
			changed = len(updated)
			return err
		})
		// A batch counts once its outer commit is confirmed, also when the
		// transaction then returned an error (a failed connection release or
		// after-commit callback): its rows are already read in the database.
		if sqloutcome.ConfirmedOuterCommit(err) {
			total += changed
		}
		if err != nil {
			return total, err
		}
		if empty {
			return total, nil
		}
	}
}

// Delete removes one inbox record of the current recipient. It returns false
// for both an absent ID and another recipient's ID; with an error it returns
// true only when the error confirms the commit. The notification and its
// delivery states are kept, so a retry never recreates the record.
func (i Inbox[M, K]) Delete(ctx context.Context, id ID[M]) (bool, error) {
	if id.IsZero() {
		return false, invalid()
	}
	ctx, release, err := i.manager.begin(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	subject, err := i.subject(ctx)
	if err != nil {
		return false, err
	}
	deleted := false
	err = i.manager.within(ctx, func(tx *database.Tx) error {
		deleted = false
		removed, err := orm.DeleteEach(ctx, tx, i.rows(subject).Where(orm.Eq(store.Inboxes.ID, model.IDFromBytes[store.Inbox](id.Bytes()))), 1)
		deleted = err == nil && len(removed) == 1
		return err
	})
	return deleted && sqloutcome.ConfirmedOuterCommit(err), err
}

// MaxPruneBatch bounds the inbox records one PruneInbox transaction deletes.
const MaxPruneBatch = 10000

// PruneInbox deletes up to limit inbox records created before cutoff across
// every recipient, oldest first; readOnly keeps unread records. A zero limit
// means 1000; the maximum is MaxPruneBatch. It returns the number deleted;
// with an error the number is 0 unless the error confirms the commit. Stop on
// an error, otherwise repeat until fewer than limit are deleted. The
// notifications and their delivery states are kept, so retries never recreate a
// pruned record. It is an operator operation: authorize its callers.
func (m *Manager) PruneInbox(ctx context.Context, cutoff time.Time, readOnly bool, limit int) (int, error) {
	if limit == 0 {
		limit = 1000
	}
	if cutoff.IsZero() || limit < 1 || limit > MaxPruneBatch {
		return 0, invalid()
	}
	before, err := temporal.NewDateTime(cutoff.UTC().Truncate(time.Microsecond))
	if err != nil {
		return 0, invalid()
	}
	ctx, release, err := m.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	f := store.Inboxes
	deleted := 0
	err = m.within(ctx, func(tx *database.Tx) error {
		deleted = 0
		predicates := []orm.Predicate[store.Inbox]{orm.Lt(f.CreatedAt, before)}
		if readOnly {
			predicates = append(predicates, orm.IsNotNull(f.ReadAt))
		}
		// One bounded DELETE ... WHERE id IN (SELECT id ... LIMIT n): no
		// rendered inbox data is loaded to choose the batch.
		oldest := rows.SelectScalar(rows.From(store.Inboxes.Query().Where(predicates...).OrderBy(orm.Asc(f.CreatedAt), orm.Asc(f.ID)).Limit(limit)), expr.AsSelected(expr.Row(expr.Value(f.ID))))
		removed, err := orm.DeleteAll(ctx, tx, expr.Where(store.Inboxes.Query(), rows.InQuery(expr.Value(f.ID), oldest)))
		deleted = int(removed)
		return err
	})
	// A rolled-back or uncertain transaction deleted nothing that is confirmed.
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return deleted, err
}
