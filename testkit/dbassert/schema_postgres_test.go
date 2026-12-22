package dbassert_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/testkit/dbassert"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

type schemaAccount struct {
	ID      model.ID[schemaAccount]
	Email   string
	Note    value.Nullable[string]
	Logins  int64
	Enabled bool
	SeenAt  value.Nullable[temporal.DateTime]
}

type schemaAccountTable struct {
	orm.Table[schemaAccount, model.ID[schemaAccount]]
	Email   orm.Text[schemaAccount, string]
	Note    orm.NullableText[schemaAccount, string]
	Logins  orm.Number[schemaAccount, int64]
	Enabled orm.Column[schemaAccount, bool]
	SeenAt  orm.NullableTime[schemaAccount, temporal.DateTime]
}

var schemaAccounts = orm.Define("accounts", func(b orm.Builder[schemaAccount], m *schemaAccount) schemaAccountTable {
	return schemaAccountTable{
		Table:   orm.TableOf(b, &m.ID),
		Email:   orm.TextOf(b, &m.Email),
		Note:    orm.NullableTextOf(b, &m.Note),
		Logins:  orm.NumberOf(b, &m.Logins),
		Enabled: orm.BoolOf(b, &m.Enabled),
		SeenAt:  orm.NullableTimeOf(b, &m.SeenAt),
	}
})

type schemaRecorder struct {
	testing.TB
	messages []string
}

func (r *schemaRecorder) Helper()             {}
func (r *schemaRecorder) Error(values ...any) { r.messages = append(r.messages, fmt.Sprint(values...)) }
func (r *schemaRecorder) Errorf(format string, values ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, values...))
}

func TestSchemaMatchesLiveCatalogue(t *testing.T) {
	db := pgtest.Isolate(t).Open(t)
	run := func(statement string) {
		t.Helper()
		if _, err := db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	compare := func() string {
		t.Helper()
		recorder := &schemaRecorder{TB: t}
		dbassert.SchemaMatches(recorder, t.Context(), db, schemaAccounts)
		return strings.Join(recorder.messages, "\n")
	}

	if got := compare(); !strings.Contains(got, "accounts: missing table") {
		t.Fatal(got)
	}

	// Domains carry their base type and NOT NULL; a generated and a defaulted
	// column the model omits are accepted.
	run("CREATE DOMAIN address AS varchar(320) NOT NULL")
	run(`CREATE TABLE accounts(id uuid PRIMARY KEY, email address, note text, logins integer NOT NULL,
		enabled boolean NOT NULL, seen_at timestamptz, serial_number bigint GENERATED ALWAYS AS IDENTITY,
		label text NOT NULL DEFAULT '', spare text)`)
	if got := compare(); got != "" {
		t.Fatal(got)
	}

	run(`ALTER TABLE accounts DROP CONSTRAINT accounts_pkey, ALTER COLUMN note SET NOT NULL,
		ALTER COLUMN enabled DROP NOT NULL, ALTER COLUMN logins TYPE text, DROP COLUMN seen_at,
		ADD COLUMN owner text NOT NULL`)
	got := compare()
	for _, want := range []string{
		"accounts.enabled: column allows NULL but the model field schemaAccount.Enabled is bool; use value.Nullable[bool] or add NOT NULL",
		"accounts.id: the table has no primary key",
		"accounts.logins: column type text cannot",
		"accounts.note: column is NOT NULL but",
		"accounts.owner: column is NOT NULL without a default",
		"accounts.seen_at: missing column for model field schemaAccount.SeenAt",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if lines := strings.Count(got, "\n"); lines != 6 {
		t.Errorf("want a heading and six differences:\n%s", got)
	}
}

func TestSchemaMatchesRefusesNothingToCompare(t *testing.T) {
	db := pgtest.Isolate(t).Open(t)
	recorder := &schemaRecorder{TB: t}
	dbassert.SchemaMatches(recorder, t.Context(), db)
	dbassert.SchemaMatches(recorder, t.Context(), nil, schemaAccounts)
	if len(recorder.messages) != 2 {
		t.Fatal(recorder.messages)
	}
}
