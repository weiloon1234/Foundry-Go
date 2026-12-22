package postgres

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
)

func TestDropNamespaceDependencyEquivalence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statements []string
		retained   bool
	}{
		{"none", []string{`CREATE TABLE @.records(id integer PRIMARY KEY, body text DEFAULT 'value')`, `CREATE VIEW @.inside_view AS SELECT * FROM @.records`}, false},
		// View and foreign-key cases also exercise the existing subprocess cleanup suite.
		{"view", []string{`CREATE TABLE @.records(id integer)`, `CREATE VIEW %.outside_view AS SELECT * FROM @.records`}, true},
		{"foreign_key", []string{`CREATE TABLE @.records(id integer PRIMARY KEY)`, `CREATE TABLE %.records(id integer REFERENCES @.records(id))`}, true},
		{"type_column", []string{`CREATE TYPE @.state AS ENUM ('ready')`, `CREATE TABLE %.records(state @.state)`}, true},
		{"default_function", []string{`CREATE FUNCTION @.answer() RETURNS integer LANGUAGE SQL AS 'SELECT 42'`, `CREATE TABLE %.records(id integer DEFAULT @.answer())`}, true},
		{"trigger", []string{`CREATE FUNCTION @.touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'`, `CREATE TABLE %.records(id integer)`, `CREATE TRIGGER touch BEFORE INSERT ON %.records FOR EACH ROW EXECUTE FUNCTION @.touch()`}, true},
		{"collation", []string{`CREATE COLLATION @.sorting FROM "C"`, `CREATE TABLE %.records(body text)`, `CREATE INDEX sorted ON %.records(body COLLATE @.sorting)`}, true},
		{"operator_class", []string{`CREATE OPERATOR CLASS @.int_ops FOR TYPE int4 USING btree AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int4,int4)`, `CREATE TABLE %.records(id integer)`, `CREATE INDEX sorted ON %.records(id @.int_ops)`}, true},
		{"sequence", []string{`CREATE SEQUENCE @.ids`, `CREATE TABLE %.records(id bigint DEFAULT nextval('@.ids'))`}, true},
		{"inheritance", []string{`CREATE TABLE @.records(id integer)`, `CREATE TABLE %.child() INHERITS (@.records)`}, true},
		{"partition", []string{`CREATE TABLE @.records(id integer) PARTITION BY RANGE(id)`, `CREATE TABLE %.child PARTITION OF @.records FOR VALUES FROM (0) TO (10)`}, true},
		{"domain", []string{`CREATE TYPE @.state AS ENUM ('ready')`, `CREATE DOMAIN %.state AS @.state`}, true},
		{"extension", []string{`CREATE EXTENSION hstore SCHEMA @`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := Config(t)
			db := Open(t)
			if tc.name == "extension" {
				var available bool
				if err := database.ScanOne(t.Context(), db, "SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_available_extensions WHERE name='hstore' AND installed_version IS NULL)", nil, &available); err != nil {
					t.Fatal(err)
				}
				if !available {
					t.Skip("extension case requires available, uninstalled hstore")
				}
			}
			if tc.name == "operator_class" {
				var superuser bool
				if err := database.ScanOne(t.Context(), db, "SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname=current_user", nil, &superuser); err != nil {
					t.Fatal(err)
				}
				if !superuser {
					t.Skip("operator class case requires a superuser test role")
				}
			}
			inside := namespacePrefix + strings.ToLower(rand.Text())
			outside := namespacePrefix + strings.ToLower(rand.Text())
			for _, name := range []string{inside, outside} {
				if _, err := db.Exec(t.Context(), `CREATE SCHEMA "`+name+`"`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if KeepSchemas(t) {
						return
					}
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					if _, err := db.Exec(ctx, `DROP SCHEMA IF EXISTS "`+name+`" CASCADE`); err != nil {
						t.Error(err)
					}
				})
			}
			for _, statement := range tc.statements {
				statement = strings.NewReplacer("@", inside, "%", outside).Replace(statement)
				if _, err := db.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			err := dropNamespace(config, inside)
			if tc.retained {
				if err == nil || !strings.Contains(err.Error(), "outside dependency") {
					t.Fatalf("expected dependency refusal, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var exists bool
			if err := database.ScanOne(t.Context(), db, "SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname=$1)", []any{inside}, &exists); err != nil {
				t.Fatal(err)
			}
			if exists != tc.retained {
				t.Fatalf("retained=%v, want %v", exists, tc.retained)
			}
		})
	}
}
