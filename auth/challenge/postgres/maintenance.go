package postgres

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth/challenge"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/orm/expr"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/challengestore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
)

// Revoke locks the subject and removes its challenge, reporting whether one existed.
// With an error, it returns true only when the error confirms the commit.
func (b *Backend) Revoke(ctx context.Context, address challenge.Address, identity model.Identity) (bool, error) {
	if _, err := address.SubjectKey(identity); err != nil {
		return false, err
	}
	removed := false
	err := b.within(ctx, func(tx *database.Tx) error {
		removed = false
		subject, present, err := lockSubject(ctx, tx, address, identity, false)
		if err != nil || !present {
			return err
		}
		found, err := orm.First(ctx, tx, entries(subject.Scope, subject.Key))
		if err != nil {
			return err
		}
		row, present := found.Get()
		if !present {
			return nil
		}
		if _, err := record(address, subject, row); err != nil {
			return err
		}
		if _, err := orm.Delete(ctx, tx, entries(subject.Scope, subject.Key), challengestore.Entries.ID, row.ID); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed && sqloutcome.ConfirmedOuterCommit(err), err
}

// Prune deletes at most limit expired challenges after locking and rechecking each
// candidate. With an error, it returns the count only when the error confirms the
// commit.
func (b *Backend) Prune(ctx context.Context, address challenge.Address, limit int) (uint64, error) {
	scope, err := address.Key()
	if err != nil {
		return 0, err
	}
	if limit < 1 || limit > challenge.MaxPrune {
		return 0, safeerror.NewFault(fault.Invalid, "invalid challenge prune limit")
	}
	var removed uint64
	err = b.within(ctx, func(tx *database.Tx) error {
		removed = 0
		now, err := b.now()
		if err != nil {
			return err
		}
		fields := challengestore.Entries
		candidates, err := rows.Read(rows.Select(rows.From(entries(scope, "").Where(orm.Lte(fields.ExpiresAt, now)).OrderBy(orm.Asc(fields.SubjectKey), orm.Asc(fields.ID)).Limit(limit)), challengestore.PruneCandidateRows, rows.Map(challengestore.PruneCandidateRows.ID, expr.Value(fields.ID)), rows.Map(challengestore.PruneCandidateRows.SubjectKey, expr.Value(fields.SubjectKey)))).All(ctx, tx)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			subject, present, err := subjectByKey(ctx, tx, address, candidate.SubjectKey)
			if err != nil {
				return err
			}
			if !present {
				return safeerror.NewFault(fault.Invalid, "stored challenge has no subject")
			}
			found, err := orm.FirstLocked(ctx, tx, orm.Lock(entries(scope, subject.Key).Where(orm.Eq(challengestore.Entries.ID, candidate.ID))))
			if err != nil {
				return err
			}
			row, present := found.Get()
			if !present {
				continue
			}
			selected, err := record(address, subject, row)
			if err != nil {
				return err
			}
			now, err := b.now()
			if err != nil {
				return err
			}
			if now.UTC().Before(selected.ExpiresAt.UTC()) {
				continue
			}
			if _, err := orm.Delete(ctx, tx, entries(scope, subject.Key), challengestore.Entries.ID, row.ID); err != nil {
				return err
			}
			removed++
		}
		return nil
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return 0, err
	}
	return removed, err
}
