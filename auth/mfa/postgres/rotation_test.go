package postgres_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/mfa"
	mfapg "github.com/weiloon1234/Foundry-Go/auth/mfa/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/internal/mfastore"
	"github.com/weiloon1234/Foundry-Go/internal/mfatest"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

func key(t *testing.T, id encryption.KeyID) encryption.Key {
	t.Helper()
	k, err := encryption.GenerateKey(id)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func ring(t *testing.T, active encryption.KeyID, keys ...encryption.Key) *encryption.Keyring {
	t.Helper()
	r, err := encryption.NewKeyring(active, keys...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// storedFactor mirrors the MFA binding: purpose plus opaque subject key and
// factor generation. It is duplicated here only to seed encrypted rows.
func storedFactor(t *testing.T, keys *encryption.Keyring, owner string, generation model.ID[mfastore.Factor]) string {
	t.Helper()
	binding, err := encryption.NewContext("auth.mfa.totp.v1", secret.New(owner+":"+generation.String()))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := keys.Encrypt(t.Context(), binding, secret.New("JBSWY3DPEHPK3PXP"+owner[60:]))
	if err != nil {
		t.Fatal(err)
	}
	return ciphertext.Encoded()
}

// Key rotation re-encrypts the bound factors under the active key in bounded
// batches without passwords or models, skips envelopes whose key is gone, and
// never overwrites a factor that changed concurrently.
func TestFactorKeyRotationReencryptsStoredFactors(t *testing.T) {
	db := pgtest.Open(t)
	schema := pgtest.Namespace(t, db)
	old, next, gone := key(t, "factors_2025"), key(t, "factors_2026"), key(t, "retired_2024")
	oldRing, newRing, goneRing := ring(t, "factors_2025", old), ring(t, "factors_2026", old, next), ring(t, "retired_2024", gone)
	address := mfa.Address{Namespace: keyspace.Namespace{Application: "rotation", Environment: "test"}, Provider: "members", Model: "rotation_members"}
	scope, err := address.Key()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := model.NewReference[struct{}](address.Model, int64(1), codec.Signed[int64]()).Identity()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := value.NewJSON(identity)
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := value.NewJSON([]string{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	created, err := temporal.NewDateTime(now)
	if err != nil {
		t.Fatal(err)
	}
	generations := map[string]model.ID[mfastore.Factor]{}
	owners := make([]string, 7)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, definition := range mfapg.Migrations() {
			for _, statement := range definition.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		for i := range owners {
			owners[i] = fmt.Sprintf("%064x", i+1)
			generation, err := model.NewIDAt[mfastore.Factor](time.Now())
			if err != nil {
				return err
			}
			generations[owners[i]] = generation
			keys := oldRing
			switch i {
			case 5:
				keys = newRing // Already rotated.
			case 6:
				keys = goneRing // Retired key no longer retained.
			}
			draft := []orm.Assignment[mfastore.Factor]{
				orm.Set(mfastore.Factors.Key(), owners[i]),
				orm.Set(mfastore.Factors.Scope, scope),
				orm.Set(mfastore.Factors.Identity, stored),
				orm.Set(mfastore.Factors.Generation, generation),
				orm.Set(mfastore.Factors.Ciphertext, storedFactor(t, keys, owners[i], generation)),
				orm.Set(mfastore.Factors.CreatedAt, created),
				orm.Set(mfastore.Factors.ConfirmedAt, created),
				orm.Set(mfastore.Factors.LastStep, 1),
				orm.Set(mfastore.Factors.RecoveryHashes, hashes),
				orm.SetNull(mfastore.Factors.PendingUntil),
			}
			if _, err := orm.Insert(t.Context(), tx, mfastore.Factors.Table, draft...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	config := mfapg.DefaultConfig()
	config.Schema = schema
	backend, err := mfapg.New(db, config)
	if err != nil {
		t.Fatal(err)
	}
	store, err := mfa.NewStore(backend, newRing, mfa.DefaultConfig(address.Namespace, "Rotation"))
	if err != nil {
		t.Fatal(err)
	}
	factors := mfatest.RotationBinding(t, store, address)
	var total mfa.Rotation
	cursor := mfa.RotationCursor{}
	for batches := 0; ; batches++ {
		if batches > 10 {
			t.Fatal("rotation did not finish")
		}
		batch, err := store.ReencryptStale(t.Context(), cursor, 2, factors)
		if err != nil {
			t.Fatal(err)
		}
		total.Reencrypted += batch.Reencrypted
		total.Failed += batch.Failed
		total.Changed += batch.Changed
		cursor = batch.Next
		if batch.Done {
			break
		}
	}
	if total.Reencrypted != 5 || total.Failed != 1 || total.Changed != 0 {
		t.Fatal("unexpected rotation outcome", total)
	}
	prefix, _ := encryption.EnvelopePrefix("factors_2026")
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		rows, err := orm.All(t.Context(), tx, mfastore.Factors.Query())
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == owners[6] {
				if strings.HasPrefix(row.Ciphertext, prefix) {
					t.Error("undecryptable factor was rewritten")
				}
				continue
			}
			if !strings.HasPrefix(row.Ciphertext, prefix) || row.Generation != generations[row.Key] {
				t.Error("factor was not rotated in place", row.Key)
			}
			binding, _ := encryption.NewContext("auth.mfa.totp.v1", secret.New(row.Key+":"+row.Generation.String()))
			ciphertext, err := encryption.ParseCiphertext(row.Ciphertext)
			if err != nil {
				return err
			}
			plain, err := newRing.Decrypt(t.Context(), binding, ciphertext)
			if err != nil || plain.Reveal() != "JBSWY3DPEHPK3PXP"+row.Key[60:] {
				t.Error("rotated factor lost its secret", err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := store.ReencryptStale(t.Context(), mfa.RotationCursor{}, mfa.MaxRotationBatch, factors)
	if err != nil || again.Reencrypted != 0 || again.Failed != 1 || !again.Done {
		t.Fatal("second pass was not idempotent", again, err)
	}
	stale, err := backend.StaleCiphertexts(t.Context(), []string{scope}, "factors_2026", "", 10)
	if err != nil || len(stale) != 1 {
		t.Fatal(len(stale), err)
	}
	changed := stale[0]
	changed.Generation, _ = model.NewIDAt[mfa.Record](time.Now())
	if replaced, err := backend.ReplaceCiphertext(t.Context(), []string{scope}, changed, stale[0].Ciphertext); err != nil || replaced {
		t.Fatal("replacement ignored the factor generation", replaced, err)
	}
	if _, err := store.ReencryptStale(t.Context(), mfa.RotationCursor{}, mfa.MaxRotationBatch+1, factors); err == nil {
		t.Fatal("unbounded rotation batch accepted")
	}
}

// Rotating one store's namespace must leave factors that belong to another
// namespace sharing the schema untouched: their rings may not retain the key
// this store just made active.
func TestFactorKeyRotationStaysInsideItsNamespace(t *testing.T) {
	db := pgtest.Open(t)
	schema := pgtest.Namespace(t, db)
	old, next := key(t, "factors_2025"), key(t, "factors_2026")
	oldRing, newRing := ring(t, "factors_2025", old), ring(t, "factors_2026", old, next)
	identity, err := model.NewReference[struct{}]("rotation_members", int64(1), codec.Signed[int64]()).Identity()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := value.NewJSON(identity)
	if err != nil {
		t.Fatal(err)
	}
	hashes, err := value.NewJSON([]string{})
	if err != nil {
		t.Fatal(err)
	}
	created, err := temporal.NewDateTime(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	namespaces := []keyspace.Namespace{{Application: "rotation", Environment: "test"}, {Application: "rotation", Environment: "other"}}
	addresses := []mfa.Address{
		{Namespace: namespaces[0], Provider: "members", Model: "rotation_members"},
		{Namespace: namespaces[1], Provider: "members", Model: "rotation_members"},
	}
	scopes, owners := make([]string, 2), make([]string, 2)
	generations := make([]model.ID[mfastore.Factor], 2)
	envelopes := make([]string, 2)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, definition := range mfapg.Migrations() {
			for _, statement := range definition.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		for i, address := range addresses {
			if scopes[i], err = address.Key(); err != nil {
				return err
			}
			if owners[i], err = address.SubjectKey(identity); err != nil {
				return err
			}
			if generations[i], err = model.NewIDAt[mfastore.Factor](time.Now()); err != nil {
				return err
			}
			envelopes[i] = storedFactor(t, oldRing, owners[i], generations[i])
			draft := []orm.Assignment[mfastore.Factor]{
				orm.Set(mfastore.Factors.Key(), owners[i]),
				orm.Set(mfastore.Factors.Scope, scopes[i]),
				orm.Set(mfastore.Factors.Identity, stored),
				orm.Set(mfastore.Factors.Generation, generations[i]),
				orm.Set(mfastore.Factors.Ciphertext, envelopes[i]),
				orm.Set(mfastore.Factors.CreatedAt, created),
				orm.Set(mfastore.Factors.ConfirmedAt, created),
				orm.Set(mfastore.Factors.LastStep, 1),
				orm.Set(mfastore.Factors.RecoveryHashes, hashes),
				orm.SetNull(mfastore.Factors.PendingUntil),
			}
			if _, err := orm.Insert(t.Context(), tx, mfastore.Factors.Table, draft...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if scopes[0] == scopes[1] || owners[0] == owners[1] {
		t.Fatal("fixture namespaces did not produce distinct scopes")
	}
	config := mfapg.DefaultConfig()
	config.Schema = schema
	backend, err := mfapg.New(db, config)
	if err != nil {
		t.Fatal(err)
	}
	store, err := mfa.NewStore(backend, newRing, mfa.DefaultConfig(namespaces[0], "Rotation"))
	if err != nil {
		t.Fatal(err)
	}
	factors := mfatest.RotationBinding(t, store, addresses[0])
	result, err := store.ReencryptStale(t.Context(), mfa.RotationCursor{}, mfa.MaxRotationBatch, factors)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reencrypted != 1 {
		t.Fatal("rotating one namespace replaced a number of factors other than its own one", result.Reencrypted)
	}
	if result.Changed != 0 || result.Failed != 0 || !result.Done {
		t.Fatal("rotation examined a factor outside the binding", result)
	}
	otherCiphertext, err := encryption.ParseCiphertext(envelopes[1])
	if err != nil {
		t.Fatal(err)
	}
	other := mfa.StoredCiphertext{Owner: owners[1], Generation: model.IDFromBytes[mfa.Record](generations[1].Bytes()), Ciphertext: otherCiphertext}
	if replaced, err := backend.ReplaceCiphertext(t.Context(), scopes[:1], other, otherCiphertext); err != nil || replaced {
		t.Fatal("replacement ignored the factor scope", replaced, err)
	}
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		rows, err := orm.All(t.Context(), tx, mfastore.Factors.Query())
		if err != nil {
			return err
		}
		for _, row := range rows {
			switch row.Key {
			case owners[1]:
				if row.Ciphertext != envelopes[1] {
					t.Error("the other namespace's factor envelope was rewritten")
				}
				binding, _ := encryption.NewContext("auth.mfa.totp.v1", secret.New(row.Key+":"+row.Generation.String()))
				ciphertext, err := encryption.ParseCiphertext(row.Ciphertext)
				if err != nil {
					return err
				}
				if _, err := oldRing.Decrypt(t.Context(), binding, ciphertext); err != nil {
					t.Error("the other namespace's factor no longer decrypts with its own ring")
				}
			case owners[0]:
				if row.Ciphertext == envelopes[0] {
					t.Error("the rotated namespace's factor was not rotated")
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
