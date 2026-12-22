package ormquerytest

import "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/encrypted"
	"github.com/weiloon1234/Foundry-Go/database/relation"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/value"
)

type pivotKeyInput string
type storedPivotKey int64
type inputKeyParent struct {
	ID    int64
	Code  value.Nullable[storedPivotKey]
	Links relation.Through[inputKeyTarget, inputKeyPivot]
}
type inputKeyTarget struct {
	ID   int64
	Code value.Nullable[storedPivotKey]
}
type inputKeyPivot struct {
	ID                 int64
	ParentID, TargetID value.Nullable[storedPivotKey]
}
type inputKeyParentTable struct {
	orm.Table[inputKeyParent, int64]
	Code  orm.NullableInputNumber[inputKeyParent, pivotKeyInput, storedPivotKey]
	Links orm.Through[inputKeyParent, inputKeyTarget, inputKeyPivot]
}
type inputKeyTargetTable struct {
	orm.Table[inputKeyTarget, int64]
	Code orm.NullableInputNumber[inputKeyTarget, pivotKeyInput, storedPivotKey]
}
type inputKeyPivotTable struct {
	orm.Table[inputKeyPivot, int64]
	ParentID, TargetID orm.NullableInputNumber[inputKeyPivot, pivotKeyInput, storedPivotKey]
}

func TestRelationWriteNullableStoredKeysWithDistinctInputs(t *testing.T) {
	for _, operation := range []string{"attach", "attach_many", "sync", "keep", "toggle", "detach", "sync_existing"} {
		for _, mode := range []string{"derived", "explicit_source", "explicit_target", "hook_override"} {
			if (operation == "detach" || operation == "sync_existing") && mode != "derived" {
				continue
			}
			t.Run(operation+"/"+mode, func(t *testing.T) {
				calls, hooks := 0, 0
				transform := func(in pivotKeyInput) (storedPivotKey, error) {
					calls++
					n, e := strconv.ParseInt(string(in), 10, 64)
					return storedPivotKey(n), e
				}
				a := orm.Define("input_key_parents", func(b orm.Builder[inputKeyParent], m *inputKeyParent) inputKeyParentTable {
					return inputKeyParentTable{orm.TableOf(b, &m.ID), orm.NullableInputNumberOf(b, &m.Code, transform), orm.ThroughOf(b, &m.Links)}
				})
				z := orm.Define("input_key_targets", func(b orm.Builder[inputKeyTarget], m *inputKeyTarget) inputKeyTargetTable {
					return inputKeyTargetTable{orm.TableOf(b, &m.ID), orm.NullableInputNumberOf(b, &m.Code, transform)}
				})
				var p inputKeyPivotTable
				var opts []orm.Option
				if mode == "hook_override" {
					opts = append(opts, orm.WithHooks(func() orm.Hooks[inputKeyPivot] {
						return orm.Hooks[inputKeyPivot]{Creating: func(_ context.Context, _ *database.Tx, w *orm.Write[inputKeyPivot]) error {
							hooks++
							if calls != 0 {
								t.Fatal("mutator ran before hook")
							}
							if !orm.WriteIsSet(w, func(v pivotKeyInput) orm.Assignment[inputKeyPivot] { return orm.Set(p.ParentID, v) }) ||
								!orm.WriteIsSet(w, func(v pivotKeyInput) orm.Assignment[inputKeyPivot] { return orm.Set(p.TargetID, v) }) {
								t.Fatal("hook draft lost the derived endpoints")
							}
							return orm.WriteSet(w, orm.Set(p.TargetID, "81"))
						}}
					}))
				}
				p = orm.Define("input_key_pivots", func(b orm.Builder[inputKeyPivot], m *inputKeyPivot) inputKeyPivotTable {
					return inputKeyPivotTable{orm.TableOf(b, &m.ID), orm.NullableInputNumberOf(b, &m.ParentID, transform), orm.NullableInputNumberOf(b, &m.TargetID, transform)}
				}, opts...)
				r := orm.ManyToManyOf(a.Links, orm.JoinKeys(a.Code, p.ParentID), orm.JoinKeys(p.TargetID, z.Code))
				var statements []string
				var binds [][]any
				db := hookDB(t, testConnector{statements: &statements, bindings: &binds, respond: func(s string) ([]string, [][]driver.Value) {
					switch {
					case strings.HasPrefix(s, "SELECT EXISTS("):
						return []string{"exists"}, [][]driver.Value{{true}}
					case strings.HasPrefix(s, "SELECT COUNT(*) FROM ("):
						return []string{"count"}, [][]driver.Value{{int64(1)}}
					case strings.Contains(s, `FROM "input_key_parents"`):
						return make([]string, 2), [][]driver.Value{{int64(1), int64(91)}}
					case strings.Contains(s, `FROM "input_key_targets"`):
						return make([]string, 2), [][]driver.Value{{int64(10), int64(81)}}
					case strings.HasPrefix(s, "SELECT") && strings.Contains(s, `FROM "input_key_pivots"`) && operation != "sync_existing":
						return make([]string, 3), nil
					default:
						return make([]string, 3), [][]driver.Value{{int64(100), int64(91), int64(81)}}
					}
				}})
				source, target := inputKeyParent{ID: 1, Code: value.Of(storedPivotKey(999))}, inputKeyTarget{ID: 10, Code: value.Of(storedPivotKey(888))}
				create := []orm.Assignment[inputKeyPivot]{orm.Set(p.Key(), 100)}
				switch mode {
				case "explicit_source":
					create = append(create, orm.Set(p.ParentID, "91"))
				case "explicit_target":
					create = append(create, orm.Set(p.TargetID, "81"))
				}
				var err error
				var attached []inputKeyPivot
				switch operation {
				case "attach":
					var out inputKeyPivot
					out, err = orm.Attach(t.Context(), db, r, source, target, create...)
					if err == nil {
						attached = []inputKeyPivot{out}
					} else if out.ID != 0 {
						t.Fatal("failed attach returned a model", out)
					}
				case "attach_many":
					attached, err = orm.AttachMany(t.Context(), db, r, source, []inputKeyTarget{target}, create...)
				case "sync", "sync_existing", "keep", "toggle":
					var out orm.PivotChanges[inputKeyPivot]
					switch operation {
					case "sync", "sync_existing":
						out, err = orm.Sync(t.Context(), db, r, source, []inputKeyTarget{target}, create, nil)
					case "keep":
						out, err = orm.SyncWithoutDetaching(t.Context(), db, r, source, []inputKeyTarget{target}, create, nil)
					case "toggle":
						out, err = orm.Toggle(t.Context(), db, r, source, []inputKeyTarget{target}, create...)
					}
					attached = out.Attached
				case "detach":
					var out []inputKeyPivot
					out, err = orm.Detach(t.Context(), db, r, source, target)
					if err == nil && len(out) != 1 {
						t.Fatal(out)
					}
				}
				readsOnly := operation == "detach" || operation == "sync_existing"
				explicit := mode == "explicit_source" || mode == "explicit_target"
				wantStatements, wantCalls, wantHooks := 5, 0, 0
				if operation == "sync" || operation == "keep" || operation == "toggle" {
					wantStatements++
				}
				if mode == "hook_override" {
					wantCalls, wantHooks = 1, 1
				}
				switch {
				case readsOnly:
					if err != nil || len(attached) != 0 {
						t.Fatal(attached, err)
					}
					wantStatements, wantCalls, wantHooks = 4, 0, 0
				case explicit:
					column := "parent_id"
					if mode == "explicit_target" {
						column = "target_id"
					}
					if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), column) || len(attached) != 0 {
						t.Fatal("accepted an explicit endpoint", attached, err)
					}
					var candidate *orm.WriteError[inputKeyPivot]
					if errors.As(err, &candidate) {
						t.Fatal("pre-write failure exposed candidate")
					}
					wantStatements = 0
				default:
					if err != nil || len(attached) != 1 {
						t.Fatal(attached, err)
					}
					if attached[0].ParentID != value.Of(storedPivotKey(91)) || attached[0].TargetID != value.Of(storedPivotKey(81)) {
						t.Fatal(attached)
					}
				}
				if calls != wantCalls || hooks != wantHooks || len(statements) != wantStatements {
					t.Fatal("calls, hooks, statements", calls, hooks, statements)
				}
				for i, s := range statements {
					if strings.HasPrefix(s, "INSERT") {
						if explicit {
							t.Fatal("invalid input executed INSERT", statements)
						}
						if fmt.Sprint(binds[i]) != "[100 91 81]" {
							t.Fatal("stored keys changed", binds[i])
						}
					}
				}
			})
		}
	}
}

func TestUpdatePivotRejectsEndpointAdjustmentBeforeSQL(t *testing.T) {
	_, _, fields, relation := writeRelationTables()
	var statements []string
	began := false
	db := hookDB(t, testConnector{statements: &statements, onBegin: func() { began = true }})
	_, err := orm.UpdatePivot(t.Context(), db, relation, writeParent{ID: 1}, writeTarget{ID: 10}, orm.Increment(fields.TargetID, 1))
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "target_id") || began || len(statements) != 0 {
		t.Fatal("endpoint adjustment escaped preflight", err, began, statements)
	}
}

type softWriteParent struct {
	ID        int64
	DeletedAt value.Nullable[temporal.DateTime]
	Links     relation.Through[writeTarget, writePivot]
}
type softWriteParentTable struct {
	orm.Table[softWriteParent, int64]
	DeletedAt orm.SoftDelete[softWriteParent, temporal.DateTime]
	Links     orm.Through[softWriteParent, writeTarget, writePivot]
}

func TestAttachRechecksBothEndpointIdentitiesAfterHooks(t *testing.T) {
	for _, endpoint := range []string{"source", "target"} {
		t.Run(endpoint, func(t *testing.T) {
			a := orm.Define("soft_write_parents", func(b orm.Builder[softWriteParent], m *softWriteParent) softWriteParentTable {
				return softWriteParentTable{orm.TableOf(b, &m.ID), orm.SoftDeleteOf(b, &m.DeletedAt), orm.ThroughOf(b, &m.Links)}
			})
			hookRan := false
			_, z, p, _ := writeRelationTables(orm.WithHooks(func() orm.Hooks[writePivot] {
				return orm.Hooks[writePivot]{Created: func(ctx context.Context, tx *database.Tx, _ orm.Changes[writePivot]) error {
					// A mutation on this same transaction must be visible to the postcondition.
					sql, key := `UPDATE "soft_write_parents" SET "deleted_at" = CURRENT_TIMESTAMP WHERE "id" = $1`, int64(1)
					if endpoint == "target" {
						sql, key = `DELETE FROM "write_targets" WHERE "id" = $1`, int64(10)
					}
					_, err := tx.Exec(ctx, sql, key)
					hookRan = err == nil
					return err
				}}
			}))
			var statements []string
			var binds [][]any
			db := hookDB(t, testConnector{statements: &statements, bindings: &binds, respond: func(s string) ([]string, [][]driver.Value) {
				if strings.HasPrefix(s, "SELECT EXISTS(") {
					if !hookRan {
						t.Fatal("postcondition ran before lifecycle")
					}
					if !strings.Contains(s, `"soft_write_parents"."deleted_at" IS NULL`) || !strings.Contains(s, `"soft_write_parents"."id" =`) || !strings.Contains(s, `"foundry_related"."id" =`) {
						t.Fatal("postcondition lost endpoint identity or visibility", s)
					}
					return []string{"exists"}, [][]driver.Value{{false}}
				}
				if strings.Contains(s, `FROM "soft_write_parents"`) {
					return make([]string, 2), [][]driver.Value{{int64(1), nil}}
				}
				return pivotTestReply(1)(s)
			}})
			// A non-primary relation key ensures the target check uses its original ID,
			// rather than allowing a replacement target with the same relation key.
			r := orm.ManyToManyOf(a.Links, orm.JoinKeys(a.Key(), p.ParentID), orm.JoinKeys(p.TargetID, z.Code))
			out, err := orm.Attach(t.Context(), db, r, softWriteParent{ID: 1}, writeTarget{ID: 10}, orm.Set(p.ID, 100), orm.Set(p.Role, "member"))
			if !errors.Is(err, fault.Invalid) || out.ID != 0 || !hookRan {
				t.Fatal(out, err, hookRan)
			}
			if len(statements) != 6 {
				t.Fatal(statements)
			}
			if got := fmt.Sprint(binds[len(binds)-1]); !strings.Contains(got, "10") {
				t.Fatal("missing original target identity", got)
			}
		})
	}
}

func TestRelationWriteLimitClassification(t *testing.T) {
	for _, mode := range []string{"current_links", "hook_candidates", "returning", "endpoint_cardinality"} {
		t.Run(mode, func(t *testing.T) {
			var opts []orm.Option
			if mode == "hook_candidates" {
				opts = append(opts, orm.WithHooks(func() orm.Hooks[writePivot] { return orm.Hooks[writePivot]{} }))
			}
			_, _, _, r := writeRelationTables(opts...)
			var statements []string
			db := hookDB(t, testConnector{statements: &statements, respond: func(s string) ([]string, [][]driver.Value) {
				if mode == "endpoint_cardinality" && strings.Contains(s, `FROM "write_targets"`) {
					return make([]string, 2), [][]driver.Value{{int64(10), int64(81)}, {int64(10), int64(81)}}
				}
				if strings.Contains(s, `FROM "write_pivots"`) || strings.HasPrefix(s, "UPDATE") {
					return make([]string, 5), pivotTestRows(2)
				}
				return pivotTestReply(1)(s)
			}})
			r = orm.WithRelationWriteLimit(r, 1)
			var err error
			if mode == "current_links" {
				_, err = orm.DetachAll(t.Context(), db, r, writeParent{ID: 1})
			} else {
				_, err = orm.Detach(t.Context(), db, r, writeParent{ID: 1}, writeTarget{ID: 10})
			}
			if mode == "endpoint_cardinality" {
				if !errors.Is(err, database.TooManyRows) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, fault.Invalid) || errors.Is(err, database.TooManyRows) {
				t.Fatal(err)
			}
			if mode == "current_links" || mode == "hook_candidates" {
				for _, s := range statements {
					if strings.HasPrefix(s, "UPDATE") || strings.HasPrefix(s, "DELETE") {
						t.Fatal("limit failure mutated pivots", statements)
					}
				}
			}
		})
	}
}

func TestRelationWriteLimitCoversOnlyRequestedLinks(t *testing.T) {
	// The source holds two links, one more than the write limit.
	for _, tc := range []struct {
		mode       string
		requested  int // Links of the requested targets.
		statements int
		refused    bool
	}{
		{mode: "detach_many", requested: 1, statements: 5},
		{mode: "update", requested: 1, statements: 5},
		{mode: "keep", requested: 1, statements: 4},
		{mode: "toggle", requested: 1, statements: 5},
		{mode: "no_targets", statements: 2},
		{mode: "requested_over_limit", requested: 2, statements: 4, refused: true},
		{mode: "sync", requested: 1, statements: 3, refused: true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			_, _, p, r := writeRelationTables()
			var statements []string
			db := hookDB(t, testConnector{statements: &statements, respond: func(s string) ([]string, [][]driver.Value) {
				if strings.Contains(s, `FROM "write_pivots"`) && strings.HasSuffix(s, "FOR UPDATE") {
					if strings.Contains(s, `"write_pivots"."target_id" =`) {
						return make([]string, 5), pivotTestRows(tc.requested)
					}
					return make([]string, 5), pivotTestRows(2)
				}
				return pivotTestReply(1)(s)
			}})
			r = orm.WithRelationWriteLimit(r, 1)
			source, targets := writeParent{ID: 1}, []writeTarget{{ID: 10}}
			update := orm.Set(p.Role, "updated")
			var err error
			switch tc.mode {
			case "update":
				_, err = orm.UpdatePivot(t.Context(), db, r, source, targets[0], update)
			case "keep":
				_, err = orm.SyncWithoutDetaching(t.Context(), db, r, source, targets, nil, nil)
			case "toggle":
				_, err = orm.Toggle(t.Context(), db, r, source, targets)
			case "no_targets":
				_, err = orm.DetachMany(t.Context(), db, r, source, []writeTarget{})
			case "sync":
				_, err = orm.Sync(t.Context(), db, r, source, targets, nil, nil)
			default:
				_, err = orm.DetachMany(t.Context(), db, r, source, targets)
			}
			if tc.refused && !errors.Is(err, fault.Invalid) || !tc.refused && err != nil {
				t.Fatal(err, statements)
			}
			if len(statements) != tc.statements {
				t.Fatal("statements", len(statements), tc.statements, statements)
			}
		})
	}
}

type sealedParent struct {
	ID    int64
	Links relation.Through[writeTarget, sealedPivot]
}
type sealedPivot struct {
	ID       int64
	ParentID int64
	TargetID int64
	Secret   value.Nullable[encrypted.Text]
}
type sealedParentTable struct {
	orm.Table[sealedParent, int64]
	Links orm.Through[sealedParent, writeTarget, sealedPivot]
}
type sealedPivotTable struct {
	orm.Table[sealedPivot, int64]
	ParentID orm.Number[sealedPivot, int64]
	TargetID orm.Number[sealedPivot, int64]
	Secret   orm.NullableEncrypted[sealedPivot, encrypted.Text]
}

func TestPivotUpdateAssignsEncryptedFieldWithoutHooks(t *testing.T) {
	for _, mode := range []string{"update", "sync"} {
		t.Run(mode, func(t *testing.T) {
			a := orm.Define("sealed_parents", func(b orm.Builder[sealedParent], m *sealedParent) sealedParentTable {
				return sealedParentTable{orm.TableOf(b, &m.ID), orm.ThroughOf(b, &m.Links)}
			})
			p := orm.Define("sealed_pivots", func(b orm.Builder[sealedPivot], m *sealedPivot) sealedPivotTable {
				return sealedPivotTable{orm.TableOf(b, &m.ID), orm.NumberOf(b, &m.ParentID), orm.NumberOf(b, &m.TargetID), orm.NullableEncryptedTextOf(b, &m.Secret)}
			})
			_, z, _, _ := writeRelationTables()
			r := orm.ManyToManyOf(a.Links, orm.JoinKeys(a.Key(), p.ParentID), orm.JoinKeys(p.TargetID, z.ID))
			var statements []string
			var binds [][]any
			db := testDB(t, testConnector{statements: &statements, bindings: &binds, respond: func(s string) ([]string, [][]driver.Value) {
				if strings.Contains(s, `FROM "sealed_parents"`) {
					return make([]string, 1), [][]driver.Value{{int64(1)}}
				}
				if strings.Contains(s, `FROM "write_targets"`) {
					return make([]string, 2), [][]driver.Value{{int64(10), int64(81)}}
				}
				return make([]string, 4), [][]driver.Value{{int64(100), int64(1), int64(10), nil}}
			}}, database.WithEncryption(sensitiveKeys(t)))
			assignment := orm.Set(p.Secret, encrypted.NewText("private"))
			source, target := sealedParent{ID: 1}, writeTarget{ID: 10}
			var updated []sealedPivot
			var err error
			if mode == "sync" {
				var changes orm.PivotChanges[sealedPivot]
				changes, err = orm.Sync(t.Context(), db, r, source, []writeTarget{target}, nil, []orm.Assignment[sealedPivot]{assignment})
				updated = changes.Updated
			} else {
				updated, err = orm.UpdatePivot(t.Context(), db, r, source, target, assignment)
			}
			if err != nil || len(updated) != 1 || len(statements) != 5 || !strings.HasPrefix(statements[4], "UPDATE") {
				t.Fatal(err, len(updated), statements)
			}
			for _, bound := range binds[4] {
				if strings.Contains(fmt.Sprintf("%s", bound), "private") {
					t.Fatal("encrypted field was bound as plaintext")
				}
			}
		})
	}
}

func TestRelationWriteSameTypeDefaultsStillRunMutators(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprint(bulk), func(t *testing.T) {
			calls := 0
			mutate := func(v int64) (int64, error) { calls++; return v, nil }
			a, z, _, _ := writeRelationTables()
			type inputPivotTable struct {
				orm.Table[writePivot, int64]
				ID        orm.Key[writePivot, int64]
				ParentID  orm.InputNumber[writePivot, int64, int64]
				TargetID  orm.InputNumber[writePivot, int64, int64]
				Role      orm.Text[writePivot, string]
				DeletedAt orm.SoftDelete[writePivot, temporal.DateTime]
			}
			p := orm.Define("write_pivots", func(b orm.Builder[writePivot], m *writePivot) inputPivotTable {
				table := orm.TableOf(b, &m.ID)
				return inputPivotTable{table, table.Key(), orm.InputNumberOf(b, &m.ParentID, mutate), orm.InputNumberOf(b, &m.TargetID, mutate), orm.TextOf(b, &m.Role), orm.SoftDeleteOf(b, &m.DeletedAt)}
			})
			r := orm.ManyToManyOf(a.Links, orm.JoinKeys(a.ID, p.ParentID), orm.JoinKeys(p.TargetID, z.ID))
			var statements []string
			db := hookDB(t, testConnector{statements: &statements, respond: pivotTestReply(1)})
			var err error
			if bulk {
				_, err = orm.AttachMany(t.Context(), db, r, writeParent{ID: 1}, []writeTarget{{ID: 10}}, orm.Set(p.ID, 100), orm.Set(p.Role, "member"))
			} else {
				_, err = orm.Attach(t.Context(), db, r, writeParent{ID: 1}, writeTarget{ID: 10}, orm.Set(p.ID, 100), orm.Set(p.Role, "member"))
			}
			if err != nil || calls != 2 || len(statements) != 4 {
				t.Fatal(err, calls, statements)
			}
		})
	}
}
