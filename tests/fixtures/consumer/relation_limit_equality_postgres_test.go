package consumer_test

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/decimal"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/temporal"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
	"slices"
	"strings"
	"testing"
)

func compareLimitedKeyGrouping[K comparable](t *testing.T, sqlType string, keys []K, stored []any, opts ...orm.ColumnOption[K]) {
	t.Helper()
	db := pgtest.Isolate(t).Open(t)
	ctx := t.Context()

	if _, err := db.Exec(ctx, `CREATE TABLE limit_children(id bigint PRIMARY KEY,fk `+sqlType+`,rank bigint NOT NULL,deleted_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	for i, key := range stored {
		if _, err := db.Exec(ctx, `INSERT INTO limit_children VALUES ($1,$2,0,NULL)`, int64(i+1), key); err != nil {
			t.Fatal(err)
		}
	}
	p, c := defineLimitedKeyTables(opts...)
	rel := orm.HasManyOf(p.Children, p.KeyValue, c.FK)
	parents := make([]limitedParent[K], len(keys))
	for i, key := range keys {
		parents[i] = limitedParent[K]{ID: int64(i + 1), Key: value.Of(key)}
	}
	for _, reverse := range []bool{false, true} {
		if reverse {
			slices.Reverse(parents)
		}
		unlimited, err := orm.LoadFrom(ctx, db, p.Query().With(rel), parents)
		if err != nil {
			t.Fatal(err)
		}
		counter := &limitRecorder{Executor: db}
		limited, err := orm.LoadFrom(ctx, counter, p.Query().With(rel.Limit(1)), parents)
		if err != nil {
			t.Fatal(err)
		}
		if counter.calls != 1 {
			t.Fatalf("expected one batch: %d", counter.calls)
		}
		total := 0
		for i, parent := range limited {
			got, loaded := parent.Children.Get()
			want, _ := unlimited[i].Children.Get()
			if !loaded || len(got) != len(want) {
				t.Fatalf("parent %d grouping changed: got %d, want %d", i, len(got), len(want))
			}
			for j := range got {
				if got[j].ID != want[j].ID {
					t.Fatal("changed child identity")
				}
			}
			total += len(got)
		}
		if total != len(stored) {
			t.Fatalf("children duplicated or lost: %d", total)
		}
	}
}

func TestLimitedRelationSQLEquality(t *testing.T) {
	for _, tc := range []struct {
		name              string
		parents, children []string
		batch             int
		refuse            bool
	}{
		{"separate_batches", []string{"a", "A"}, []string{"a"}, 1, true},
		{"collapsed_key", []string{"a", "A"}, []string{"a", "A"}, 2, true},
		{"same_spelling", []string{"a"}, []string{"a"}, 2, false},
		{"different_spelling", []string{"a"}, []string{"A"}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := pgtest.Isolate(t).Open(t)
			ctx := t.Context()
			{
				rows, err := db.Query(ctx, `SELECT 1 FROM pg_collation WHERE collprovider='i' LIMIT 1`)
				if err != nil {
					t.Fatal(err)
				}
				available := rows.Next()
				rowErr := rows.Err()
				rows.Close()
				if rowErr != nil {
					t.Fatal(rowErr)
				}
				if !available {
					t.Skip("server has no ICU collations")
				}
				if _, err := db.Exec(ctx, `CREATE COLLATION limit_casefold (provider=icu,locale='und-u-ks-level2',deterministic=false)`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec(ctx, `CREATE TABLE limit_children(id bigint PRIMARY KEY,fk text COLLATE limit_casefold,rank bigint NOT NULL,deleted_at timestamptz)`); err != nil {
				t.Fatal(err)
			}
			for i, key := range tc.children {
				if _, err := db.Exec(ctx, `INSERT INTO limit_children VALUES ($1,$2,0,NULL)`, int64(i+1), key); err != nil {
					t.Fatal(err)
				}
			}
			p, c := defineLimitedKeyTables[string]()
			parents := make([]limitedParent[string], len(tc.parents))
			for i, key := range tc.parents {
				parents[i] = limitedParent[string]{ID: int64(i + 1), Key: value.Of(key)}
			}
			rel := orm.HasManyOf(p.Children, p.KeyValue, c.FK)
			q := orm.WithRelationLimits(p.Query().With(rel.Limit(1)), orm.RelationLimits{BatchSize: tc.batch, MaxRows: 10, MaxDepth: 4})
			got, err := orm.LoadFrom(ctx, db, q, parents)
			if tc.refuse {
				if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "related row key does not match requested keys; check key equality semantics") || got != nil {
					t.Fatalf("expected equality refusal, got %v", err)
				}
			} else {
				if err != nil || len(got) != 1 {
					t.Fatal(err)
				}
				children, loaded := got[0].Children.Get()
				if !loaded || len(children) != 1 || children[0].ID != 1 {
					t.Fatal("same spelling failed")
				}
			}
			for _, parent := range parents {
				if parent.Children.IsLoaded() {
					t.Fatal("failure mutated caller parents")
				}
			}
			if tc.name == "different_spelling" {
				if _, err := orm.LoadFrom(ctx, db, p.Query().With(rel), parents); !errors.Is(err, fault.Invalid) {
					t.Fatal("unlimited relation should also refuse", err)
				}
			}
		})
	}
}

func TestLimitedRelationDecimalIdentity(t *testing.T) {
	for _, spelling := range []string{"1.0", "1.00"} {
		t.Run(spelling, func(t *testing.T) {
			key, err := decimal.Parse(spelling)
			if err != nil {
				t.Fatal(err)
			}
			stored := "1.00"
			if spelling == "1.00" {
				stored = "1.0"
			}
			compareLimitedKeyGrouping(t, "numeric", []decimal.Decimal{key}, []any{stored}, orm.Codec(codec.Decimal()))
		})
	}
}

func TestLimitedRelationFallbackKeys(t *testing.T) {
	t.Run("float64", func(t *testing.T) {
		compareLimitedKeyGrouping(t, "float8", []float64{1.5, 2.5}, []any{float64(1.5), float64(2.5)})
	})
	t.Run("xid", func(t *testing.T) {
		// xid has equality but no ordering operator; the driver decodes it to a number.
		c := codec.New(func(v string) (driver.Value, error) { return v, nil }, func(raw any) (string, error) { return fmt.Sprint(raw), nil })
		compareLimitedKeyGrouping(t, "xid", []string{"10", "20"}, []any{"10", "20"}, orm.Codec(c.WithParameterType(codec.TypeText)))
	})
	t.Run("interval", func(t *testing.T) {
		compareLimitedKeyGrouping(t, "interval", []temporal.Interval{temporal.Days(1), temporal.Days(2)}, []any{"1 day", "2 days"}, orm.Codec(codec.Interval()))
	})
	for _, specified := range []bool{false, true} {
		t.Run(fmt.Sprintf("bytes_kind_%v", specified), func(t *testing.T) {
			c := codec.New(func(v [2]byte) (driver.Value, error) { return []byte{v[0], v[1]}, nil }, func(raw any) ([2]byte, error) {
				data, ok := raw.([]byte)
				if !ok || len(data) != 2 {
					return [2]byte{}, fmt.Errorf("invalid binary key")
				}
				return [2]byte{data[0], data[1]}, nil
			})
			if specified {
				c = c.WithParameterType(codec.TypeBytes)
			}
			compareLimitedKeyGrouping(t, "bytea", [][2]byte{{0, 1}, {0, 2}}, []any{[]byte{0, 1}, []byte{0, 2}}, orm.Codec(c))
		})
	}
}

func TestLimitedRelationRefusesKeysItsCodecRewrites(t *testing.T) {
	db := pgtest.Isolate(t).Open(t)
	if _, err := db.Exec(t.Context(), `CREATE TABLE limit_children(id bigint PRIMARY KEY,fk text,rank bigint NOT NULL,deleted_at timestamptz); INSERT INTO limit_children VALUES (1,'1',0,NULL)`); err != nil {
		t.Fatal(err)
	}
	rewriting := codec.New(func(v string) (driver.Value, error) { return v, nil }, func(raw any) (string, error) {
		return strings.TrimLeft(fmt.Sprint(raw), "0"), nil
	}).WithParameterType(codec.TypeText)
	p, c := defineLimitedKeyTables(orm.Codec(rewriting))
	parents := []limitedParent[string]{{ID: 1, Key: value.Of("01")}, {ID: 2, Key: value.Of("1")}}
	recorder := &limitRecorder{Executor: db}
	query := orm.WithRelationLimits(p.Query().With(orm.HasManyOf(p.Children, p.KeyValue, c.FK).Limit(1)), orm.RelationLimits{BatchSize: 1, MaxRows: 10, MaxDepth: 4})
	if _, err := orm.LoadFrom(t.Context(), recorder, query, parents); !errors.Is(err, fault.Invalid) || recorder.calls != 0 {
		t.Fatalf("calls %d, error %v", recorder.calls, err)
	}
	if loaded, err := orm.LoadFrom(t.Context(), recorder, query, parents[1:]); err != nil {
		t.Fatal(err)
	} else if children, ok := loaded[0].Children.Get(); !ok || len(children) != 1 {
		t.Fatal("an unchanged key did not load", children)
	}
}
