// Package postgres persists session credentials through Foundry-owned PostgreSQL
// models and explicit migrations. It borrows an existing pool and never migrates
// or connects during construction.
package postgres

import (
	"context"
	"net/netip"
	"reflect"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sessionstore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/sqlscope"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Config explicitly selects the schema used by both migrations and runtime.
// Clock is server-side application time, sampled after any subject lock the
// operation takes. Instances sharing a store need synchronized clocks. Tests may inject testkit.Clock.
type Config struct {
	// Schema is the PostgreSQL schema holding the session tables; apply Migrations in the same one. It must be a
	// valid SQL name, and DefaultConfig sets "public".
	Schema string
	// Clock is the time source for issuance, expiry and confirmation. A nil clock is refused; DefaultConfig
	// sets clock.System.
	Clock clock.Clock
}

// DefaultConfig returns the public schema and system clock.
func DefaultConfig() Config { return Config{Schema: "public", Clock: clock.System{}} }

// Validate requires a valid SQL schema and a non-nil clock.
func (c Config) Validate() error {
	if !sqlname.Valid(c.Schema) || c.Clock == nil {
		return safeerror.NewFault(fault.Invalid, "session PostgreSQL adapter requires a schema and clock")
	}
	v := reflect.ValueOf(c.Clock)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if v.IsNil() {
			return safeerror.NewFault(fault.Invalid, "session PostgreSQL clock is nil")
		}
	}
	return nil
}

// Backend persists authoritative sessions in PostgreSQL using a borrowed database pool.
type Backend struct {
	db     *database.DB
	config Config
}

// New validates configuration and creates an adapter borrowing db.
func New(db *database.DB, config Config) (*Backend, error) {
	if db == nil {
		return nil, safeerror.NewFault(fault.Invalid, "session PostgreSQL adapter requires a database pool")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Backend{db: db, config: config}, nil
}

var _ session.Backend = (*Backend)(nil)

func (b *Backend) within(ctx context.Context, fn func(*database.Tx) error) error {
	if b == nil || b.db == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "session PostgreSQL operation requires a backend and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.db.Transaction(ctx, func(tx *database.Tx) error {
		// Infrastructure statement: values cannot parameterize schema identifiers.
		// Schema passed the shared SQL identifier validator at construction.
		if err := sqlscope.SetLocal(ctx, tx, b.config.Schema); err != nil {
			return err
		}
		return fn(tx)
	}, database.TxOptions{Isolation: database.ReadCommitted})
}
func (b *Backend) now() (time.Time, error) {
	now := b.config.Clock.Now().UTC().Truncate(time.Microsecond)
	instant, err := temporal.NewDateTime(now)
	if err != nil {
		return time.Time{}, err
	}
	if instant.IsZero() {
		return time.Time{}, safeerror.NewFault(fault.Invalid, "session clock returned zero time")
	}
	return now, nil
}
func entries(scope, subject string) orm.Query[sessionstore.Entry] {
	f := sessionstore.Entries
	q := sessionstore.Entries.Query().Where(orm.Eq(f.Scope, scope))
	if subject != "" {
		q = q.Where(orm.Eq(f.SubjectKey, subject))
	}
	return q
}
func lockSubject(ctx context.Context, tx *database.Tx, address session.Address, identity model.Identity, create bool) (sessionstore.Subject, bool, error) {
	scope, err := address.Key()
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	key, err := address.SubjectKey(identity)
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	if create {
		data, err := value.NewJSON(identity)
		if err != nil {
			return sessionstore.Subject{}, false, err
		}
		draft := []orm.Assignment[sessionstore.Subject]{orm.Set(sessionstore.Subjects.Key(), key), orm.Set(sessionstore.Subjects.Scope, scope), orm.Set(sessionstore.Subjects.Identity, data)}
		// First-subject races can hit the primary key or UNIQUE (key, scope).
		// Cover both, then retain the scoped locking read and identity checks.
		if _, err := orm.Upsert(ctx, tx, sessionstore.Subjects.Query(), orm.OnConflict[sessionstore.Subject]().DoNothing(), draft...); err != nil {
			return sessionstore.Subject{}, false, err
		}
	}
	return lockSubjectKey(ctx, tx, address, key)
}
func lockSubjectKey(ctx context.Context, tx *database.Tx, address session.Address, key string) (sessionstore.Subject, bool, error) {
	scope, err := address.Key()
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	found, err := orm.FirstLocked(ctx, tx, orm.Lock(sessionstore.Subjects.Query().Where(orm.Eq(sessionstore.Subjects.Scope, scope)).Where(orm.Eq(sessionstore.Subjects.Key(), key))))
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	subject, present := found.Get()
	if !present {
		return sessionstore.Subject{}, false, nil
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	expected, err := address.SubjectKey(identity)
	if err != nil {
		return sessionstore.Subject{}, false, err
	}
	if key != expected || subject.Scope != scope {
		return sessionstore.Subject{}, false, safeerror.NewFault(fault.Invalid, "stored session subject scope is inconsistent")
	}
	return subject, true, nil
}
func record(address session.Address, subject sessionstore.Subject, row sessionstore.Entry) (session.Record, error) {
	scope, err := address.Key()
	if err != nil {
		return session.Record{}, err
	}
	if row.Scope != scope || row.SubjectKey != subject.Key || subject.Scope != scope {
		return session.Record{}, safeerror.NewFault(fault.Invalid, "stored session address does not match subject")
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return session.Record{}, err
	}
	expected, err := address.SubjectKey(identity)
	if err != nil {
		return session.Record{}, err
	}
	if subject.Key != expected {
		return session.Record{}, safeerror.NewFault(fault.Invalid, "stored session subject does not match its identity")
	}
	hash, err := session.ParseDigest(row.SecretHash)
	if err != nil {
		return session.Record{}, err
	}
	var device auth.Device
	if text, present := row.ClientIP.Get(); present {
		if device.ClientIP, err = netip.ParseAddr(text); err != nil {
			return session.Record{}, safeerror.NewFault(fault.Invalid, "stored session client address is invalid")
		}
	}
	device.UserAgent, _ = row.UserAgent.Get()
	var confirmed value.Optional[temporal.DateTime]
	if at, present := row.ConfirmedAt.Get(); present {
		confirmed = value.Set(at)
	}
	var impersonator value.Optional[session.Impersonator]
	var impersonatorHash session.Digest
	if text, present := row.ImpersonatorIdentity.Get(); present {
		actor, err := value.ParseJSON[model.Identity](text)
		if err != nil {
			return session.Record{}, err
		}
		subject, err := actor.Decode()
		if err != nil {
			return session.Record{}, err
		}
		guard, _ := row.ImpersonatorGuard.Get()
		id, _ := row.ImpersonatorSession.Get()
		impersonator = value.Set(session.Impersonator{Subject: subject, Guard: auth.GuardName(guard), Session: model.IDFromBytes[session.Record](id.Bytes())})
	}
	if text, present := row.ImpersonatorHash.Get(); present {
		impersonatorHash, err = session.ParseDigest(text)
		if err != nil {
			return session.Record{}, err
		}
	}
	result := session.Record{ID: model.IDFromBytes[session.Record](row.ID.Bytes()), Address: address, Subject: identity, Hash: hash, Assurance: auth.Assurance(row.Assurance), Remember: row.Remember, Lifetime: session.Lifetime{Idle: time.Duration(row.IdleNanos), Absolute: row.ExpiresAt.UTC().Sub(row.CreatedAt.UTC()), Sliding: row.Sliding}, CreatedAt: row.CreatedAt, LastSeenAt: row.LastSeenAt, IdleExpiresAt: row.IdleExpiresAt, ExpiresAt: row.ExpiresAt, Device: device, ConfirmedAt: confirmed, Impersonator: impersonator, ImpersonatorHash: impersonatorHash}
	return result, result.Validate(address)
}
