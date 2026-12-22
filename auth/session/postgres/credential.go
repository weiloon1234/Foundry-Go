package postgres

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sessionstore"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/value"
)

func validateCredential(address session.Address, hash session.Digest) error {
	if err := address.Validate(); err != nil {
		return err
	}
	if hash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "session credential hash is empty")
	}
	return nil
}

// credential takes the stable subject lock before locking/re-reading its session
// row. Rotation, revocation, consumption and resume share this order. The initial lookup is only a
// locator; it cannot authenticate a row that changed while waiting for the lock.
func credential(ctx context.Context, tx *database.Tx, address session.Address, hash session.Digest) (sessionstore.Subject, sessionstore.Entry, bool, error) {
	scope, err := address.Key()
	if err != nil {
		return sessionstore.Subject{}, sessionstore.Entry{}, false, err
	}
	f := sessionstore.Entries
	locator, err := orm.First(ctx, tx, entries(scope, "").Where(orm.Eq(f.SecretHash, hash.Hex())))
	if err != nil {
		return sessionstore.Subject{}, sessionstore.Entry{}, false, err
	}
	first, present := locator.Get()
	if !present {
		return sessionstore.Subject{}, sessionstore.Entry{}, false, nil
	}
	subject, present, err := lockSubjectKey(ctx, tx, address, first.SubjectKey)
	if err != nil || !present {
		return sessionstore.Subject{}, sessionstore.Entry{}, false, err
	}
	locked, err := orm.FirstLocked(ctx, tx, orm.Lock(entries(scope, subject.Key).Where(orm.Eq(f.SecretHash, hash.Hex())).Where(orm.Eq(sessionstore.Entries.ID, first.ID))))
	if err != nil {
		return sessionstore.Subject{}, sessionstore.Entry{}, false, err
	}
	row, present := locked.Get()
	return subject, row, present, nil
}

// Lookup is the per-request read path: one schema-qualified statement joins
// the session and its subject without a transaction or row lock, so requests
// never wait for the subject lock that issuance, rotation and revocation take.
// Expiry is checked against the clock sampled after the read. A sliding
// session records activity only when it is older than TouchInterval, with one
// conditional UPDATE that cannot revive a removed, rotated or expired row. A
// revocation committing concurrently with this read applies from the next scope.
func (b *Backend) Lookup(ctx context.Context, address session.Address, hash session.Digest, touch bool) (value.Optional[session.Record], error) {
	if err := validateCredential(address, hash); err != nil {
		return value.Optional[session.Record]{}, err
	}
	if b == nil || b.db == nil || ctx == nil {
		return value.Optional[session.Record]{}, safeerror.NewFault(fault.Invalid, "session PostgreSQL operation requires a backend and context")
	}
	scope, err := address.Key()
	if err != nil {
		return value.Optional[session.Record]{}, err
	}
	rows, err := b.readSessions(ctx, b.db, 1, `WHERE e.scope = $1 AND e.secret_hash = $2`, scope, hash.Hex())
	if err != nil || len(rows) == 0 {
		return value.Optional[session.Record]{}, err
	}
	current, err := record(address, rows[0].subject, rows[0].entry)
	if err != nil {
		return value.Optional[session.Record]{}, err
	}
	now, err := b.now()
	if err != nil {
		return value.Optional[session.Record]{}, err
	}
	// An impersonation session ends as soon as its actor session is revoked or
	// expires; it can never outlive the actor.
	if !current.Live(now) || !rows[0].actorLive(now) {
		return value.Optional[session.Record]{}, nil
	}
	if touch && current.NeedsTouch(now) {
		updated, live, err := current.Touch(now)
		if err != nil {
			return value.Optional[session.Record]{}, err
		}
		if !live {
			return value.Optional[session.Record]{}, nil
		}
		result, err := b.db.Exec(ctx, `UPDATE `+b.sessions()+` SET last_seen_at = $4, idle_expires_at = $5 WHERE id = $1 AND scope = $2 AND secret_hash = $3 AND last_seen_at < $4 AND idle_expires_at > $6 AND expires_at > $6`,
			current.ID.String(), scope, hash.Hex(), updated.LastSeenAt.UTC(), updated.IdleExpiresAt.UTC(), now)
		if err != nil {
			return value.Optional[session.Record]{}, err
		}
		if result.RowsAffected == 1 {
			current = updated
		}
	}
	return value.Set(current), nil
}

// Rotate atomically replaces a live session's digest and records activity, omitting
// missing or expired sessions.
func (b *Backend) Rotate(ctx context.Context, address session.Address, old, next session.Digest) (value.Optional[session.Record], error) {
	if err := validateCredential(address, old); err != nil {
		return value.Optional[session.Record]{}, err
	}
	if next.IsZero() || next.Equal(old) {
		return value.Optional[session.Record]{}, safeerror.NewFault(fault.Invalid, "session rotation requires a new secret hash")
	}
	var result value.Optional[session.Record]
	err := b.within(ctx, func(tx *database.Tx) error {
		subject, row, present, err := credential(ctx, tx, address, old)
		if err != nil || !present {
			return err
		}
		current, err := record(address, subject, row)
		if err != nil {
			return err
		}
		now, err := b.now()
		if err != nil {
			return err
		}
		current, live, err := current.Touch(now)
		if err != nil || !live {
			return err
		}
		draft := []orm.Assignment[sessionstore.Entry]{orm.Set(sessionstore.Entries.SecretHash, next.Hex()), orm.Set(sessionstore.Entries.LastSeenAt, current.LastSeenAt), orm.Set(sessionstore.Entries.IdleExpiresAt, current.IdleExpiresAt)}
		row, err = orm.Update(ctx, tx, entries(subject.Scope, subject.Key), sessionstore.Entries.ID, row.ID, draft...)
		if err != nil {
			return err
		}
		updated, err := record(address, subject, row)
		if err != nil {
			return err
		}
		result = value.Set(updated)
		return nil
	})
	if err != nil {
		return value.Optional[session.Record]{}, err
	}
	return result, nil
}

// Revoke atomically deletes the session matching hash and reports whether it existed.
// With an error, it returns true only when the error confirms the commit.
func (b *Backend) Revoke(ctx context.Context, address session.Address, hash session.Digest) (bool, error) {
	if err := validateCredential(address, hash); err != nil {
		return false, err
	}
	removed := false
	err := b.within(ctx, func(tx *database.Tx) error {
		removed = false
		subject, row, present, err := credential(ctx, tx, address, hash)
		if err != nil || !present {
			return err
		}
		if _, err := record(address, subject, row); err != nil {
			return err
		}
		if _, err := orm.Delete(ctx, tx, entries(subject.Scope, subject.Key), sessionstore.Entries.ID, row.ID); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed && sqloutcome.ConfirmedOuterCommit(err), err
}
