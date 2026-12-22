package ormauth

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

// PasswordModel returns the Lookup, Lock, Hash and Rehash callbacks of a model of
// table. login is the column matched against the normalized login value, unique
// in the database; hash is its required stored password column. Lookup and Rehash
// use db's primary pool; Lock selects the row FOR UPDATE by primary key in the
// issuance transaction. Rehash replaces the hash only while the old one is still
// stored and omits the result when it is not; every other error, including an
// unknown commit outcome, is returned unchanged.
//
// RequiresMFA is left nil, so auth.NewPasswordLogin refuses the binding until the
// application states its factor policy. Replace a callback for a special case. A
// nil database or a hash column of another declaration is refused by Validate, and
// so by NewPasswordLogin, with the reason.
//
// Example: binding := ormauth.PasswordModel(db, models.Users.Table, models.Users.Email, models.Users.PasswordHash)
func PasswordModel[M model.Identifiable, K comparable, I, LI, LP any, LK orm.ColumnKind, LR orm.ColumnRole, HP any, HK orm.RequiredColumnKind, HR orm.ColumnRole](db *database.DB, table orm.Table[M, K], login orm.ColumnHandle[M, I, LI, LP, LK, LR], hash orm.ColumnHandle[M, password.Hash, password.Hash, HP, HK, HR]) auth.PasswordModel[M, I] {
	identity := orm.IdentityOf(table, table.Key())
	stored, err := orm.FoundryStoredReader(table, hash, sqlowner.Metadata())
	if err == nil {
		err = identity.Validate()
	}
	if db == nil {
		err = safeerror.NewFault(fault.Invalid, "the ORM password model requires a database")
	}
	if err != nil {
		return auth.FoundryRefusedPasswordModel[M, I](err, sqlowner.Metadata())
	}
	return auth.PasswordModel[M, I]{
		Lookup: func(ctx context.Context, key I) (value.Optional[M], error) {
			return orm.First(ctx, db.Primary(), table.Query().Where(orm.Eq(login, key)))
		},
		Lock: func(ctx context.Context, tx *database.Tx, subject M) (value.Optional[M], error) {
			id := identity.ReferenceOf(subject).Key()
			return orm.FirstLocked(ctx, tx, orm.Lock(table.Query().Where(orm.Eq(table.Key(), id))))
		},
		Hash: stored,
		Rehash: func(ctx context.Context, subject M, old, next password.Hash) (value.Optional[M], error) {
			id := identity.ReferenceOf(subject).Key()
			updated, err := orm.Update(ctx, db, table.Query().Where(orm.Eq(hash, old)), table.Key(), id, orm.Set(hash, next))
			if lostRehash(err) {
				return value.Optional[M]{}, nil
			}
			if err != nil {
				return value.Optional[M]{}, err
			}
			return value.Set(updated), nil
		},
	}
}

// lostRehash reports that no row still stored the old hash. A write that committed,
// or may have, is never a lost race, whatever its follow-up callbacks returned.
func lostRehash(err error) bool {
	for _, outcome := range []database.Code{database.CommitUnknown, database.AfterCommitFailed} {
		if matched, failed := callback.ErrorIsResult(err, outcome); matched || failed != nil {
			return false
		}
	}
	return callback.ErrorIs(err, database.NotFound)
}
