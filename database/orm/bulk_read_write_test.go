package orm

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/encrypted"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	"github.com/weiloon1234/Foundry-Go/value"
)

type bulkRow struct {
	ID     int64
	Name   string
	Note   value.Nullable[string]
	Secret value.Nullable[encrypted.Text]
}

type bulkFields struct {
	Table[bulkRow, int64]
	Name   Text[bulkRow, string]
	Note   NullableText[bulkRow, string]
	Secret NullableEncrypted[bulkRow, encrypted.Text]
}

func bulkTable() bulkFields {
	return Define("bulk_rows", func(b Builder[bulkRow], m *bulkRow) bulkFields {
		return bulkFields{TableOf(b, &m.ID), TextOf(b, &m.Name), NullableTextOf(b, &m.Note), NullableEncryptedTextOf(b, &m.Secret)}
	})
}

func bulkValues(ids ...int64) [][]driver.Value {
	rows := make([][]driver.Value, len(ids))
	for i, id := range ids {
		rows[i] = []driver.Value{id, "name", nil, nil}
	}
	return rows
}

var bulkColumns = []string{"id", "name", "note", "secret"}

func TestSetNullableFollowsSetAndSetNull(t *testing.T) {
	r := bulkTable()
	bound := func(a Assignment[bulkRow]) string {
		t.Helper()
		if a.err != nil {
			t.Fatal(a.err)
		}
		v, err := a.core.Bind()
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s=%v sealed=%t", a.core.Field.Column, v, a.core.Seal != nil)
	}
	for _, text := range []string{"", "value"} {
		if got, want := bound(SetNullable(r.Note, value.Of(text))), bound(Set(r.Note, text)); got != want {
			t.Fatal(got, want)
		}
	}
	if got, want := bound(SetNullable(r.Note, value.Null[string]())), bound(SetNull(r.Note)); got != want {
		t.Fatal(got, want)
	}
	secret := SetNullable(r.Secret, value.Of(encrypted.NewText("private")))
	if secret.err != nil || secret.core.Seal == nil {
		t.Fatal("encrypted value lost its sealer", secret.err)
	}
	cleared := SetNullable(r.Secret, value.Null[encrypted.Text]())
	if reference := SetNull(r.Secret); cleared.err != nil || (cleared.core.Seal == nil) != (reference.core.Seal == nil) {
		t.Fatal("encrypted null differs from SetNull", cleared.err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", secret, secret, secret), "private") {
		t.Fatal("assignment disclosed its value")
	}

	var omitted value.Optional[value.Nullable[string]]
	if got := SetNullableIfPresent(nil, r.Note, omitted); len(got) != 0 {
		t.Fatal("omitted value was assigned")
	}
	for _, supplied := range []value.Nullable[string]{value.Null[string](), value.Of("")} {
		got := SetNullableIfPresent(nil, r.Note, value.Set(supplied))
		if len(got) != 1 || bound(got[0]) != bound(SetNullable(r.Note, supplied)) {
			t.Fatal("supplied value was not assigned", got)
		}
	}
}

func TestOverrideAssignmentsReplaceByColumn(t *testing.T) {
	r := bulkTable()
	base := []Assignment[bulkRow]{Set(r.Name, "base"), SetNull(r.Note)}
	columns := func(as []Assignment[bulkRow]) string {
		parts := make([]string, len(as))
		for i, a := range as {
			v, err := a.core.Bind()
			if err != nil {
				t.Fatal(err)
			}
			parts[i] = fmt.Sprintf("%s=%v", a.core.Field.Column, v)
		}
		return strings.Join(parts, " ")
	}
	got := FoundryOverrideAssignments(base, []Assignment[bulkRow]{Set(r.Note, "note"), Set(r.Key(), 7), Set(r.Name, "over")}, sqlowner.Metadata())
	if columns(got) != "name=over note=note id=7" {
		t.Fatal(columns(got))
	}
	if columns(base) != "name=base note=<nil>" {
		t.Fatal("override changed its draft", columns(base))
	}
	twice := FoundryOverrideAssignments(base, []Assignment[bulkRow]{Set(r.Name, "one"), Set(r.Name, "two")}, sqlowner.Metadata())
	_, err := planWrite(r.Query().state, querycore.InsertModel, twice, false)
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "more than once: bulk_rows.name") || strings.Contains(err.Error(), "two") {
		t.Fatal("repeated override", err)
	}
	broken := FoundryOverrideAssignments(base, []Assignment[bulkRow]{{}}, sqlowner.Metadata())
	if len(broken) != 3 {
		t.Fatal("an uninitialized assignment replaced a column")
	}
	denied := FoundryOverrideAssignments(base, nil, sqlowner.MetadataSeal{})
	if len(denied) != 3 || denied[2].err == nil {
		t.Fatal("zero capability accepted")
	}
}

func TestFindManyBatchesDistinctKeys(t *testing.T) {
	r := bulkTable()
	var statements []string
	responses := [][]int64{{1}, {501}, {1201}}
	db := testDB(t, testConnector{statements: &statements, respond: func(string) ([]string, [][]driver.Value) {
		return bulkColumns, bulkValues(responses[len(statements)-1]...)
	}})

	empty, err := FindMany(t.Context(), db, r.Table, nil)
	if err != nil || empty == nil || len(empty) != 0 || len(statements) != 0 {
		t.Fatal("empty keys", empty, err, statements)
	}

	keys := make([]int64, 0, 1203)
	for id := int64(1); id <= 1201; id++ {
		keys = append(keys, id)
	}
	keys = append(keys, 1, 1201)
	found, err := FindMany(t.Context(), db, r.Table, keys)
	if err != nil {
		t.Fatal(err)
	}
	if len(statements) != 3 || len(found) != 3 || found[1].ID != 1 || found[501].ID != 501 || found[1201].ID != 1201 {
		t.Fatal("batches", len(statements), found)
	}
}

func TestFindManyReturnsNoPartialMap(t *testing.T) {
	r := bulkTable()
	keys := make([]int64, 501)
	for i := range keys {
		keys[i] = int64(i + 1)
	}
	var statements []string
	failing := testDB(t, testConnector{statements: &statements, respondBound: func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
		if len(statements) > 1 {
			return nil, nil, errors.New("second batch failed")
		}
		return bulkColumns, bulkValues(1), nil
	}})
	if found, err := FindMany(t.Context(), failing, r.Table, keys); err == nil || found != nil {
		t.Fatal("partial result", found, err)
	}
	unrequested := testDB(t, testConnector{columns: bulkColumns, values: bulkValues(1, 9)})
	if found, err := FindMany(t.Context(), unrequested, r.Table, []int64{1}); !errors.Is(err, fault.Invalid) || found != nil {
		t.Fatal("unrequested row", found, err)
	}
	if found, err := FindMany(t.Context(), unrequested, Table[bulkRow, int64]{}, []int64{1}); err == nil || found != nil {
		t.Fatal("uninitialized table", found, err)
	}
}

func TestFindManyFromKeepsItsQuery(t *testing.T) {
	r := bulkTable()
	var statements []string
	db := testDB(t, testConnector{statements: &statements, columns: bulkColumns, values: bulkValues(1)})
	narrowed := r.Query().Where(Eq(r.Name, "name"))
	found, err := FindManyFrom(t.Context(), db, narrowed, r.Key(), []int64{1, 2, 1})
	if err != nil || len(found) != 1 || found[1].Name != "name" {
		t.Fatal("filtered lookup", found, err)
	}
	if len(statements) != 1 || !strings.Contains(statements[0], `WHERE ("bulk_rows"."name" = $1) AND ("bulk_rows"."id" = ANY($2))`) {
		t.Fatal(statements)
	}

	statements = nil
	for name, call := range map[string]func() (map[int64]bulkRow, error){
		"order": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, narrowed.OrderBy(Asc(r.Name)), r.Key(), []int64{1})
		},
		"limit": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, narrowed.Limit(1), r.Key(), []int64{1})
		},
		"offset": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, narrowed.Offset(1), r.Key(), []int64{1})
		},
		"zero key": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, narrowed, Key[bulkRow, int64]{}, []int64{1})
		},
		"other key": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, narrowed, bulkTable().Key(), []int64{1})
		},
		"no query": func() (map[int64]bulkRow, error) {
			return FindManyFrom(t.Context(), db, Query[bulkRow]{}, r.Key(), []int64{1})
		},
	} {
		if found, err := call(); !errors.Is(err, fault.Invalid) || found != nil || len(statements) != 0 {
			t.Fatal(name, found, err, statements)
		}
	}
}

func TestAllWithinRefusesMoreRows(t *testing.T) {
	r := bulkTable()
	var statements []string
	var bindings [][]any
	db := testDB(t, testConnector{statements: &statements, bindings: &bindings, columns: bulkColumns, values: bulkValues(1, 2, 3)})
	limit := func() string {
		last := bindings[len(bindings)-1]
		return fmt.Sprint(last[len(last)-1])
	}

	for _, refused := range []int{0, -1} {
		if got, err := AllWithin(t.Context(), db, r.Query(), refused); !errors.Is(err, fault.Invalid) || got != nil || len(statements) != 0 {
			t.Fatal("maximum", refused, got, err)
		}
	}
	got, err := AllWithin(t.Context(), db, r.Query(), 2)
	if !errors.Is(err, ErrRowLimit) || got != nil || limit() != "3" {
		t.Fatal("over the maximum", got, err, bindings)
	}
	if got, err = AllWithin(t.Context(), db, r.Query(), 3); err != nil || len(got) != 3 || limit() != "4" {
		t.Fatal("at the maximum", got, err, bindings)
	}
	if _, err = AllWithin(t.Context(), db, r.Query().Limit(100), 3); err != nil || limit() != "4" {
		t.Fatal("larger limit", err, bindings)
	}
	// The fake returns three rows whatever the limit; only the statement matters.
	if _, err = AllWithin(t.Context(), db, r.Query().Limit(2), 5); err != nil || limit() != "2" {
		t.Fatal("smaller limit", err, bindings)
	}
}
