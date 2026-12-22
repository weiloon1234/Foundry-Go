package publisher

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/outboxstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// MaxOperationBatch bounds the rows one operator transaction changes. Callers
// repeat a batch until it reports zero rows, so locks stay short.
const MaxOperationBatch = 10000

// Selection addresses failed rows for requeue or inspection. A zero ID and empty
// Kind select every failed row; ID selects exactly one; Kind selects one
// producer family such as "job" or "event". A zero Limit means 1000 for Requeue
// and RequeueAll and 100 for Failed.
type Selection struct {
	// ID restricts the selection to one failed message; zero matches any. A set Kind must also match.
	ID MessageID
	// Kind restricts the selection to one producer family, "job" or "event"; empty matches any.
	Kind string
	// Limit is the most rows per transaction: 1 to MaxOperationBatch for Requeue and RequeueAll, where zero
	// means 1000, and 1 to 100 for Failed, where zero means 100.
	Limit int
}

func (s Selection) validate() (Selection, error) {
	if s.Limit == 0 {
		s.Limit = 1000
	}
	if s.Limit < 1 || s.Limit > MaxOperationBatch || s.Kind != "" && !identifier.Semantic(s.Kind) {
		return s, safeerror.NewFault(fault.Invalid, "invalid outbox selection kind or batch limit")
	}
	return s, nil
}
func (s Selection) predicates() []orm.Predicate[outboxstore.Message] {
	fields := outboxstore.Messages
	result := []orm.Predicate[outboxstore.Message]{orm.Eq(fields.PublishState, outbox.PublicationFailed)}
	if !s.ID.IsZero() {
		result = append(result, orm.Eq(fields.ID, model.IDFromBytes[outboxstore.Message](s.ID.Bytes())))
	}
	if s.Kind != "" {
		result = append(result, orm.Eq(fields.Kind, s.Kind))
	}
	return result
}

// Requeue makes up to Limit failed rows pending again with a fresh attempt
// budget and immediate eligibility. Delivery remains at least once: the stable
// destination identity still deduplicates a row that was accepted before it
// failed. It returns the number of rows changed in this committed batch. With
// an error, the count is 0 unless the error confirms the commit.
func (p *Publisher) Requeue(ctx context.Context, selection Selection) (int, error) {
	return p.requeue(ctx, selection, nil)
}

// RequeueAll requeues rows that are failed when their batch runs, up to the
// highest matching failed ID at the start. Each row is requeued at most once
// per run, including a row in that range that first fails before its batch.
// It returns the total confirmed changes alongside any error.
func (p *Publisher) RequeueAll(ctx context.Context, selection Selection) (int, error) {
	selection, err := selection.validate()
	if err != nil {
		return 0, err
	}
	cursor := requeueCursor{}
	total := 0
	for {
		count, err := p.requeue(ctx, selection, &cursor)
		total += count
		if err != nil || count < selection.Limit || cursor.after == cursor.through {
			return total, err
		}
	}
}

type requeueCursor struct{ after, through model.ID[outboxstore.Message] }

func (p *Publisher) requeue(ctx context.Context, selection Selection, cursor *requeueCursor) (int, error) {
	selection, err := selection.validate()
	if err != nil {
		return 0, err
	}
	if p == nil || p.writer == nil || ctx == nil {
		return 0, safeerror.NewFault(fault.Invalid, "outbox requeue requires an initialized publisher and context")
	}
	now, err := temporal.NewDateTime(p.config.Clock.Now().Truncate(time.Microsecond))
	if err != nil {
		return 0, err
	}
	fields := outboxstore.Messages
	changed := 0
	err = p.writer.Transaction(ctx, func(tx *database.Tx) error {
		changed = 0
		query := fields.Query().Where(selection.predicates()...)
		locked := orm.Lock(query.OrderBy(orm.Asc(fields.CreatedAt), orm.Asc(fields.ID))).SkipLocked()
		if cursor != nil {
			if cursor.through.IsZero() {
				last, err := orm.First(ctx, tx, query.OrderBy(orm.Desc(fields.ID)))
				if err != nil || !last.IsSet() {
					return err
				}
				row, _ := last.Get()
				cursor.through = row.ID
			}
			id := expr.Value(fields.ID)
			query = expr.Where(query, expr.UUIDLessOrEqual(id, cursor.through))
			if !cursor.after.IsZero() {
				query = expr.Where(query, expr.UUIDGreater(id, cursor.after))
			}
			locked = orm.Lock(query.OrderBy(orm.Asc(fields.ID)))
		}
		rows, err := orm.AllLocked(ctx, tx, locked.Limit(selection.Limit))
		if err != nil {
			return err
		}
		for _, row := range rows {
			draft := []orm.Assignment[outboxstore.Message]{orm.Set(fields.PublishState, outbox.Pending), orm.Set(fields.PublishAttempts, 0), orm.Set(fields.PublishAfter, now), orm.Set(fields.PublishReason, "")}
			if _, err := orm.Update(ctx, tx, outboxstore.Messages.Table.Query(), outboxstore.Messages.Table.Key(), row.ID, draft...); err != nil {
				return err
			}
			changed++
			if cursor != nil {
				cursor.after = row.ID
			}
		}
		return nil
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return changed, err
}

// Prune deletes up to limit published rows whose publication completed before
// cutoff. Pending and failed rows are never pruned. Keep the retention longer
// than any window in which a consumer may reload a message by its outbox ID.
// With an error, the count is 0 unless the error confirms the commit.
func (p *Publisher) Prune(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if limit == 0 {
		limit = 1000
	}
	if p == nil || p.writer == nil || ctx == nil || limit < 1 || limit > MaxOperationBatch || cutoff.IsZero() {
		return 0, safeerror.NewFault(fault.Invalid, "outbox prune requires a publisher, cutoff and batch limit")
	}
	before, err := temporal.NewDateTime(cutoff.UTC().Truncate(time.Microsecond))
	if err != nil {
		return 0, err
	}
	fields := outboxstore.Messages
	deleted := 0
	err = p.writer.Transaction(ctx, func(tx *database.Tx) error {
		// One bounded DELETE ... WHERE id IN (SELECT id ... LIMIT n): no row
		// (payload included) is loaded to choose the batch. A concurrent prune
		// of the same rows waits, then deletes none of them twice.
		oldest := rows.SelectScalar(rows.FromModel(outboxstore.Messages.Query().Where(orm.Eq(fields.PublishState, outbox.Published), orm.Lt(fields.PublishedAt, before)).OrderBy(orm.Asc(fields.PublishedAt), orm.Asc(fields.ID)).Limit(limit)), expr.AsSelected(expr.Row(expr.Value(fields.ID))))
		removed, err := orm.DeleteAll(ctx, tx, expr.Where(outboxstore.Messages.Query(), rows.InQuery(expr.Value(fields.ID), oldest)).Where(orm.Eq(fields.PublishState, outbox.Published)))
		deleted = int(removed)
		return err
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return deleted, err
}

// Failure is safe operator metadata for one failed row: no payload, origin or
// error text. Reason is the bounded persisted classification.
type Failure struct {
	ID          MessageID          `json:"id"`
	Kind        string             `json:"kind"`
	Destination outbox.Destination `json:"destination"`
	Name        string             `json:"name"`
	Version     uint32             `json:"version"`
	Attempts    uint32             `json:"attempts"`
	Reason      string             `json:"reason"`
	CreatedAt   time.Time          `json:"created_at"`
}

// Failed lists up to Limit (at most 100) of the oldest failed rows matching the
// selection. Requeue or narrow by kind/ID to see further failures; Stats reports
// the total count.
func (p *Publisher) Failed(ctx context.Context, selection Selection) ([]Failure, error) {
	if selection.Limit == 0 {
		selection.Limit = 100
	}
	selection, err := selection.validate()
	if err != nil {
		return nil, err
	}
	if p == nil || p.writer == nil || ctx == nil || selection.Limit > 100 {
		return nil, safeerror.NewFault(fault.Invalid, "outbox failure listing requires a publisher, context and at most 100 rows")
	}
	fields := outboxstore.Messages
	var result []Failure
	err = p.writer.Transaction(ctx, func(tx *database.Tx) error {
		result = nil
		rows, err := orm.All(ctx, tx, outboxstore.Messages.Query().Where(selection.predicates()...).OrderBy(orm.Asc(fields.CreatedAt), orm.Asc(fields.ID)).Limit(selection.Limit))
		if err != nil {
			return err
		}
		for _, row := range rows {
			result = append(result, Failure{ID: model.IDFromBytes[Publication](row.ID.Bytes()), Kind: row.Kind, Destination: row.Destination, Name: row.Name, Version: row.Version, Attempts: row.PublishAttempts, Reason: row.PublishReason, CreatedAt: row.CreatedAt.UTC()})
		}
		return nil
	}, database.TxOptions{ReadOnly: true})
	return result, err
}

// Stats counts rows by publication state. Counting a large published backlog
// scans its partial index; prune published rows to keep this cheap.
type Stats struct {
	Pending   int64 `json:"pending"`
	Published int64 `json:"published"`
	Failed    int64 `json:"failed"`
}

// Stats counts pending, published, and failed messages in a read-only transaction.
func (p *Publisher) Stats(ctx context.Context) (Stats, error) {
	if p == nil || p.writer == nil || ctx == nil {
		return Stats{}, safeerror.NewFault(fault.Invalid, "outbox stats require an initialized publisher and context")
	}
	fields := outboxstore.Messages
	var stats Stats
	err := p.writer.Transaction(ctx, func(tx *database.Tx) error {
		for _, item := range []struct {
			state  outbox.PublicationState
			target *int64
		}{{outbox.Pending, &stats.Pending}, {outbox.Published, &stats.Published}, {outbox.PublicationFailed, &stats.Failed}} {
			count, err := orm.Count(ctx, tx, outboxstore.Messages.Query().Where(orm.Eq(fields.PublishState, item.state)))
			if err != nil {
				return err
			}
			*item.target = count
		}
		return nil
	}, database.TxOptions{ReadOnly: true})
	return stats, err
}
