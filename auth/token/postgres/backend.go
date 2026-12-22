package postgres

import (
	"context"
	"net/netip"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/sqlscope"
	"github.com/weiloon1234/Foundry-Go/internal/tokenstore"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Config selects the same schema used by explicit migrations. Instances sharing
// a store need synchronized clocks; tests may inject a shared testkit.Clock.
type Config struct {
	// Schema is the PostgreSQL schema holding the token tables; apply Migrations in the same one. It must be a
	// valid SQL name, and DefaultConfig sets "public".
	Schema string
	// Clock is the time source for issuance and expiry. A nil clock is refused; DefaultConfig sets clock.System.
	Clock clock.Clock
}

// DefaultConfig returns the public schema and system clock.
func DefaultConfig() Config { return Config{Schema: "public", Clock: clock.System{}} }

// Validate requires a valid SQL schema and a non-nil clock.
func (c Config) Validate() error {
	if !sqlname.Valid(c.Schema) || credential.IsNil(c.Clock) {
		return safeerror.NewFault(fault.Invalid, "token PostgreSQL adapter requires a schema and clock")
	}
	return nil
}

// Backend borrows a pool. Issuance, refresh, revocation and ticket issuance own
// a read-committed transaction; request verification, activity recording,
// listing, ticket redemption and pruning are single statements without an
// explicit one. RevokeAllIn and ConsumePendingIn join verified caller
// transactions. It never retries writes or connects at construction.
type Backend struct {
	db     *database.DB
	config Config
}

// New validates configuration and creates an adapter borrowing db.
func New(db *database.DB, config Config) (*Backend, error) {
	if db == nil {
		return nil, safeerror.NewFault(fault.Invalid, "token PostgreSQL adapter requires a database pool")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Backend{db: db, config: config}, nil
}

var _ token.Backend = (*Backend)(nil)

func (b *Backend) within(ctx context.Context, fn func(*database.Tx) error) error {
	if b == nil || b.db == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "token PostgreSQL operation requires a backend and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.db.Transaction(ctx, func(tx *database.Tx) error {
		// Generated model queries resolve through this schema; set-based and hot-path
		// statements qualify it explicitly. Schema passed the identifier validator.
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
		return time.Time{}, safeerror.NewFault(fault.Invalid, "token clock returned zero time")
	}
	return now, nil
}
func families(scope, subject string) orm.Query[tokenstore.Family] {
	f := tokenstore.Families
	q := tokenstore.Families.Query().Where(orm.Eq(f.Scope, scope))
	if subject != "" {
		q = q.Where(orm.Eq(f.SubjectKey, subject))
	}
	return q
}
func entries(scope string, family model.ID[tokenstore.Family]) orm.Query[tokenstore.Entry] {
	f := tokenstore.Entries
	q := tokenstore.Entries.Query().Where(orm.Eq(f.Scope, scope))
	if !family.IsZero() {
		q = q.Where(orm.Eq(f.FamilyID, family))
	}
	return q
}
func validateCredential(address token.Address, hash token.Digest) error {
	if err := address.Validate(); err != nil {
		return err
	}
	if hash.IsZero() {
		return safeerror.NewFault(fault.Invalid, "token credential hash is empty")
	}
	return nil
}
func lockSubject(ctx context.Context, tx *database.Tx, address token.Address, identity model.Identity, create bool) (tokenstore.Subject, bool, error) {
	scope, err := address.Key()
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	key, err := address.SubjectKey(identity)
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	if create {
		data, err := value.NewJSON(identity)
		if err != nil {
			return tokenstore.Subject{}, false, err
		}
		draft := []orm.Assignment[tokenstore.Subject]{orm.Set(tokenstore.Subjects.Key(), key), orm.Set(tokenstore.Subjects.Scope, scope), orm.Set(tokenstore.Subjects.Identity, data)}
		// Both the primary key and (key, scope) are unique. Concurrent first
		// inserts can conflict on either index; naming only the primary key
		// leaves the other violation unhandled. Re-read and validate below.
		if _, err := orm.Upsert(ctx, tx, tokenstore.Subjects.Query(), orm.OnConflict[tokenstore.Subject]().DoNothing(), draft...); err != nil {
			return tokenstore.Subject{}, false, err
		}
	}
	return subjectByKey(ctx, tx, address, key, true)
}
func subjectByKey(ctx context.Context, tx *database.Tx, address token.Address, key string, lock bool) (tokenstore.Subject, bool, error) {
	scope, err := address.Key()
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	q := tokenstore.Subjects.Query().Where(orm.Eq(tokenstore.Subjects.Scope, scope))
	var found value.Optional[tokenstore.Subject]
	if lock {
		found, err = orm.FirstLocked(ctx, tx, orm.Lock(q.Where(orm.Eq(tokenstore.Subjects.Key(), key))))
	} else {
		found, err = orm.First(ctx, tx, q.Where(orm.Eq(tokenstore.Subjects.Key(), key)))
	}
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	subject, present := found.Get()
	if !present {
		return tokenstore.Subject{}, false, nil
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	expected, err := address.SubjectKey(identity)
	if err != nil {
		return tokenstore.Subject{}, false, err
	}
	if subject.Key != expected || subject.Key != key || subject.Scope != scope {
		return tokenstore.Subject{}, false, safeerror.NewFault(fault.Invalid, "stored token subject is inconsistent")
	}
	return subject, true, nil
}
func record(address token.Address, subject tokenstore.Subject, family tokenstore.Family, entry tokenstore.Entry) (token.Record, error) {
	scope, err := address.Key()
	if err != nil {
		return token.Record{}, err
	}
	if subject.Scope != scope || family.Scope != scope || entry.Scope != scope || family.SubjectKey != subject.Key || entry.FamilyID != family.ID || entry.Generation > family.Generation || family.Generation > family.RotationLimit {
		return token.Record{}, safeerror.NewFault(fault.Invalid, "stored token generation does not match its family")
	}
	identity, err := subject.Identity.Decode()
	if err != nil {
		return token.Record{}, err
	}
	key, err := address.SubjectKey(identity)
	if err != nil {
		return token.Record{}, err
	}
	if key != subject.Key {
		return token.Record{}, safeerror.NewFault(fault.Invalid, "stored token subject does not match identity")
	}
	names, err := family.Scopes.Decode()
	if err != nil {
		return token.Record{}, err
	}
	access, err := token.ParseDigest(entry.AccessHash)
	if err != nil {
		return token.Record{}, err
	}
	var refresh value.Optional[token.Digest]
	if text, present := entry.RefreshHash.Get(); present {
		hash, err := token.ParseDigest(text)
		if err != nil {
			return token.Record{}, err
		}
		refresh = value.Set(hash)
	}
	var refreshExpiry value.Optional[temporal.DateTime]
	if expiry, present := entry.RefreshExpiresAt.Get(); present {
		refreshExpiry = value.Set(expiry)
	}
	var device auth.Device
	if text, present := family.ClientIP.Get(); present {
		if device.ClientIP, err = netip.ParseAddr(text); err != nil {
			return token.Record{}, safeerror.NewFault(fault.Invalid, "stored token client address is invalid")
		}
	}
	device.UserAgent, _ = family.UserAgent.Get()
	result := token.Record{ID: model.IDFromBytes[token.Record](family.ID.Bytes()), Address: address, Subject: identity, Name: family.Name, Scopes: names, Mode: token.Mode(family.Mode), Assurance: auth.Assurance(family.Assurance), AccessHash: access, RefreshHash: refresh, Lifetime: token.Lifetime{Access: time.Duration(family.AccessNanos), RefreshIdle: time.Duration(family.RefreshIdleNanos), Absolute: family.ExpiresAt.UTC().Sub(family.CreatedAt.UTC())}, RotationLimit: family.RotationLimit, Generation: entry.Generation, CreatedAt: family.CreatedAt, IssuedAt: entry.IssuedAt, LastSeenAt: entry.LastSeenAt, AccessExpiresAt: entry.AccessExpiresAt, RefreshExpiresAt: refreshExpiry, ExpiresAt: family.ExpiresAt, Device: device}
	return result, result.Validate(address)
}
func currentRecord(ctx context.Context, tx *database.Tx, address token.Address, subject tokenstore.Subject, family tokenstore.Family) (token.Record, error) {
	found, err := orm.First(ctx, tx, entries(family.Scope, family.ID).Where(orm.Eq(tokenstore.Entries.Generation, family.Generation)))
	if err != nil {
		return token.Record{}, err
	}
	row, present := found.Get()
	if !present {
		return token.Record{}, safeerror.NewFault(fault.Invalid, "stored token family has no current generation")
	}
	return record(address, subject, family, row)
}
func familyDraft(r token.Record, scope, subject string) ([]orm.Assignment[tokenstore.Family], error) {
	// Persist an empty JSON array rather than null for a deliberate empty grant.
	names := append([]auth.AccessScopeName{}, r.Scopes...)
	scopes, err := value.NewJSON(names)
	if err != nil {
		return nil, err
	}
	draft := []orm.Assignment[tokenstore.Family]{
		orm.Set(tokenstore.Families.ID, model.IDFromBytes[tokenstore.Family](r.ID.Bytes())),
		orm.Set(tokenstore.Families.Scope, scope),
		orm.Set(tokenstore.Families.SubjectKey, subject),
		orm.Set(tokenstore.Families.Name, r.Name),
		orm.Set(tokenstore.Families.Scopes, scopes),
		orm.Set(tokenstore.Families.Mode, uint8(r.Mode)),
		orm.Set(tokenstore.Families.Assurance, uint8(r.Assurance)),
		orm.Set(tokenstore.Families.AccessNanos, int64(r.Lifetime.Access)),
		orm.Set(tokenstore.Families.RefreshIdleNanos, int64(r.Lifetime.RefreshIdle)),
		orm.Set(tokenstore.Families.RotationLimit, r.RotationLimit),
		orm.Set(tokenstore.Families.Generation, r.Generation),
		orm.Set(tokenstore.Families.CreatedAt, r.CreatedAt),
		orm.Set(tokenstore.Families.ExpiresAt, r.ExpiresAt),
	}
	// Zero device metadata is stored as NULL.
	if r.Device.ClientIP.IsValid() {
		draft = append(draft, orm.Set(tokenstore.Families.ClientIP, r.Device.ClientIP.String()))
	} else {
		draft = append(draft, orm.SetNull(tokenstore.Families.ClientIP))
	}
	if r.Device.UserAgent != "" {
		draft = append(draft, orm.Set(tokenstore.Families.UserAgent, r.Device.UserAgent))
	} else {
		draft = append(draft, orm.SetNull(tokenstore.Families.UserAgent))
	}
	return draft, nil
}
func entryDraft(r token.Record, scope string) ([]orm.Assignment[tokenstore.Entry], error) {
	id, err := model.NewIDAt[tokenstore.Entry](time.Now())
	if err != nil {
		return nil, err
	}
	draft := []orm.Assignment[tokenstore.Entry]{
		orm.Set(tokenstore.Entries.ID, id),
		orm.Set(tokenstore.Entries.Scope, scope),
		orm.Set(tokenstore.Entries.FamilyID, model.IDFromBytes[tokenstore.Family](r.ID.Bytes())),
		orm.Set(tokenstore.Entries.Generation, r.Generation),
		orm.Set(tokenstore.Entries.AccessHash, r.AccessHash.Hex()),
		orm.Set(tokenstore.Entries.IssuedAt, r.IssuedAt),
		orm.Set(tokenstore.Entries.LastSeenAt, r.LastSeenAt),
		orm.Set(tokenstore.Entries.AccessExpiresAt, r.AccessExpiresAt),
	}
	if hash, present := r.RefreshHash.Get(); present {
		draft = append(draft, orm.Set(tokenstore.Entries.RefreshHash, hash.Hex()))
	} else {
		draft = append(draft, orm.SetNull(tokenstore.Entries.RefreshHash))
	}
	if expiry, present := r.RefreshExpiresAt.Get(); present {
		draft = append(draft, orm.Set(tokenstore.Entries.RefreshExpiresAt, expiry))
	} else {
		draft = append(draft, orm.SetNull(tokenstore.Entries.RefreshExpiresAt))
	}
	return draft, nil
}
