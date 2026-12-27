package modelcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

// insertModels declares one model of each shape that changes what an insert must
// supply. § stands for a backquote.
const insertModels = `package app

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/relation"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

//foundry:model table=employees var=Employees key=ID
type Employee struct {
	ID        model.ID[Employee]
	Name      string
	Salary    int
	HiredAt   time.Time
	Nickname  value.Nullable[string]
	Badge     string                    §foundry:"default=database"§
	CreatedAt time.Time                 §foundry:"role=created-at"§
	UpdatedAt time.Time                 §foundry:"role=updated-at"§
	DeletedAt value.Nullable[time.Time] §foundry:"role=soft-delete"§
	Manager   relation.One[Employee]
}

// A natural key has no member, so only Key() selects it.
//foundry:model table=countries var=Countries key=Code
type Country struct {
	Code  string
	Title string
}

//foundry:model table=counters var=Counters key=ID
type Counter struct {
	ID    int64 §foundry:"member=ID"§
	Total int
}

//foundry:model table=accounts var=Accounts key=ID
type Account struct {
	ID model.ID[Account] §foundry:"key-role=input,member=ID,input=string"§
}

func (Account) MutateID(string) (model.ID[Account], error) { return model.ID[Account]{}, nil }

//foundry:model table=sessions var=Sessions key=ID
type Session struct {
	ID    model.ID[Session] §foundry:"default=database"§
	Token string
}

//foundry:model table=searches var=Searches key=ID
type Search struct {
	ID    model.ID[Search]
	Query string §foundry:"member=Words"§
}

//foundry:model table=audits var=Audits key=ID hooks=auditHooks
type Audit struct {
	ID   model.ID[Audit]
	Text string
}

func auditHooks() orm.Hooks[Audit] { return orm.Hooks[Audit]{} }

//foundry:model table=notes var=Notes key=ID
type Note struct {
	ID   model.ID[Note]
	Text string
}

func noteHooks() orm.Hooks[Note] { return orm.Hooks[Note]{} }

//foundry:model table=ledgers var=Ledgers key=ID
type Ledger struct {
	ID   model.ID[Ledger]
	Text string
}

func archive(name string) orm.Table[Ledger, model.ID[Ledger]] {
	return orm.Define(name, func(b orm.Builder[Ledger], l *Ledger) orm.Table[Ledger, model.ID[Ledger]] {
		return orm.TableOf(b, &l.ID)
	})
}

//foundry:model table=drafts var=Drafts key=ID
type Draft struct {
	ID   model.ID[Draft]
	Text string
}

func shadow[M any]() orm.Table[M, int64] { return orm.Table[M, int64]{} }

var _ = shadow[Draft]

//foundry:model table=moves var=Moves key=ID
type Move struct {
	ID   model.ID[Move]
	From string
	To   string
}

func rename() {
	moves := Moves
	moves.From = moves.To
}

//foundry:model table=teams var=Teams key=ID
type Team struct {
	ID    model.ID[Team]
	Name  string
	Motto string
}

var renamedTeams = TeamTable{Table: Teams.Table, Name: Teams.Motto}

//foundry:model table=crews var=Crews key=ID
type Crew struct {
	ID    model.ID[Crew]
	Name  string
	Motto string
}

func swap() {
	crews := Crews
	name := &crews.Name
	*name = crews.Motto
}

func helper([]orm.Assignment[Employee]) {}

func touch(context.Context, *database.DB) {}
`

// insertCases are functions that each insert. want lists their judged calls in
// source order, separated by ";": "skip" for one that is not compared, "ok" for
// a complete one, or the missing fields of each finding, separated by "|".
var insertCases = []struct{ name, body, want string }{
	{"complete", "orm.Insert(ctx, db, E.Table, «N», «S», «H»)", "ok"},
	{"one field", "orm.Insert(ctx, db, E.Table, «N», «H»)", "Salary"},
	{"two fields", "orm.Insert(ctx, db, E.Table, «N»)", "Salary and HiredAt"},
	{"nothing", "orm.Insert(ctx, db, E.Table)", "Name, Salary and HiredAt"},
	{"optional fields only", "orm.Insert(ctx, db, E.Table, orm.SetNull(E.Nickname), orm.Set(E.Badge, \"x\"), orm.Set(E.CreatedAt, time.Time{}), «N», «S», «H»)", "ok"},
	{"set nullable", "orm.Insert(ctx, db, E.Table, orm.SetNullable(E.Nickname, value.Null[string]()), «N», «S», «H»)", "ok"},
	{"natural key", "orm.Insert(ctx, db, Countries.Table, orm.Set(Countries.Title, \"x\"))", "Code"},
	{"key method", "orm.Insert(ctx, db, Countries.Table, orm.Set(Countries.Key(), \"MY\"), orm.Set(Countries.Title, \"x\"))", "ok"},
	{"text key", "orm.Insert(ctx, db, Countries.Table, orm.Set(orm.TextKey((Countries.Table.Key())), \"MY\"), orm.Set((Countries.Title), \"x\"))", "ok"},
	{"number key", "orm.Insert(ctx, db, Counters.Table, orm.Set(orm.NumberKey(Counters.Key()), 1), orm.Set(Counters.Total, 1))", "ok"},
	{"number key member", "orm.Insert(ctx, db, Counters.Table, orm.Set(Counters.ID, 1))", "Total"},
	{"distinct input", "orm.Insert(ctx, db, Accounts.Table)", "ID"},
	{"distinct input set", "orm.Insert(ctx, db, Accounts.Table, orm.Set(Accounts.ID, \"x\"))", "ok"},
	{"database key", "orm.Insert(ctx, db, Sessions.Table)", "Token"},
	{"renamed member", "orm.Insert(ctx, db, Searches.Table, orm.Set(Searches.Words, \"x\"))", "ok"},
	{"local handle", "name, again := E.Name, 1\n_ = again\nalias := name\norm.Insert(ctx, db, E.Table, orm.Set(alias, \"a\"), «S», «H»)", "ok"},
	{"local table", "employees := E\norm.Insert(ctx, db, employees.Table, orm.Set(employees.Name, \"a\"), «S»)", "HiredAt"},
	{"reassigned handle", "name := E.Name\nif flag {\nname = E.Badge\n}\norm.Insert(ctx, db, E.Table, orm.Set(name, \"a\"), «S», «H»)", "skip"},
	{"handle from two values", "name := E.Name\nvar ok bool\nname, ok = E.Badge, flag\n_ = ok\norm.Insert(ctx, db, E.Table, orm.Set(name, \"a\"), «S», «H»)", "skip"},
	{"handle of a parameter", "set := func(name orm.Text[Employee, string]) {\nif flag {\nname = E.Name\n}\norm.Insert(ctx, db, E.Table, orm.Set(name, \"a\"), «S», «H»)\n}\nset(E.Badge)", "skip"},
	{"addressed handle", "name := E.Name\np := &name\n*p = E.Badge\norm.Insert(ctx, db, E.Table, orm.Set(name, \"a\"), «S», «H»)", "skip"},
	{"other assignment", "sets := orm.SetIfPresent(nil, E.Name, value.Set(\"a\"))\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"assignment variable", "one := «N»\norm.Insert(ctx, db, E.Table, one, «S», «H»)", "skip"},
	{"slice literal", "sets := «L»{«N», «S»}\norm.Insert(ctx, db, E.Table, sets...)", "HiredAt"},
	{"literal spread", "orm.Insert(ctx, db, E.Table, «L»{«N», «S», «H»}...)", "ok"},
	{"conditional append", "var sets «L»\nsets = append(sets, «N»)\nif flag {\nsets = append(sets, «S», «H»)\n}\n_, _ = len(sets), cap(sets)\nfor range sets {\n}\norm.Insert(ctx, db, E.Table, sets...)", "ok"},
	{"append of lists", "base := make(«L», 0, 3)\nmore := «L»{«S»}\nsets := append(base, more...)\norm.Insert(ctx, db, E.Table, append(sets, «N»)...)", "skip"},
	{"appended lists", "base := make(«L», 0, 3)\nmore := «L»{«S»}\nvar sets = append(base, more...)\nsets = append(sets, «N»)\norm.Insert(ctx, db, E.Table, sets...)", "HiredAt"},
	{"shared storage", "base := make(«L», 0, 3)\nsets := append(base, «N»)\nother := append(base, «S», «H»)\n_ = len(other)\norm.Insert(ctx, db, E.Table, sets...)", "ok"},
	{"read in a closure", "sets := «L»{«N»}\nfunc() {\norm.Insert(ctx, db, E.Table, sets...)\n}()", "Salary and HiredAt"},
	{"assigned in a closure", "sets := «L»{«N»}\nfunc() {\nsets = append(sets, «S», «H»)\n}()\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"passed to a helper", "sets := «L»{«N»}\nhelper(sets)\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"changed by index", "sets := «L»{«N», «N», «N»}\nsets[1], sets[2] = «S», «H»\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"sliced", "sets := «L»{«N»}\nsets = sets[:0]\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"aliased", "sets := «L»{«N»}\nalias := sets\nalias[0] = «S»\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"appended into a field", "var holder struct{ sets «L» }\nsets := «L»{«N»}\nholder.sets = append(sets, «S»)\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"parameter list", "given = append(given, «N»)\norm.Insert(ctx, db, E.Table, given...)", "skip"},
	{"package list", "orm.Insert(ctx, db, E.Table, shared...)", "skip"},
	{"function result", "orm.Insert(ctx, db, E.Table, build()...)", "skip"},
	{"self append cycle", "a := «L»{«N»}\nb := append(a, «S»)\na = append(b, «H»)\norm.Insert(ctx, db, E.Table, a...)", "ok"},
	{"function value", "insert := orm.Insert[Employee, model.ID[Employee]]\ninsert(ctx, db, E.Table, «N», «S»)", "HiredAt"},
	{"insert many", "orm.InsertMany(ctx, db, E.Table, [][]orm.Assignment[Employee]{{«N», «S», «H»}, {«N»}, «L»{«S», «H»}})", "Salary and HiredAt|Name"},
	{"insert each", "row := «L»{«N», «S»}\nif flag {\nrow = append(row, «H»)\n}\norm.InsertEach(ctx, db, E.Table, [][]orm.Assignment[Employee]{row})", "ok"},
	{"create each", "var drafts [][]orm.Assignment[Employee]\nfor range 3 {\nrow := «L»{«N»}\nrow = append(row, «S»)\ndrafts = append(drafts, row)\n}\norm.CreateEach(ctx, db, E.Query(), drafts)", "HiredAt"},
	{"indexed rows", "rows := make([][]orm.Assignment[Employee], 2)\nfor i := range rows {\nrows[i] = «L»{«N», «S», «H»}\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"indexed row list", "rows := make([][]orm.Assignment[Employee], 1)\nrow := «L»{«N»}\nrows[0] = row\norm.InsertMany(ctx, db, E.Table, rows)\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt;Salary and HiredAt"},
	{"appended rows", "rows := append([][]orm.Assignment[Employee](nil), «L»{«N»})\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"rows of rows", "first := [][]orm.Assignment[Employee]{{«N», «S»}}\nall := append(first, «L»{«N», «S», «H»})\norm.InsertMany(ctx, db, E.Table, all)", "HiredAt"},
	{"rows of another batch", "common := [][]orm.Assignment[Employee]{{«N», «S», «H»}}\nfirst := append(common, «L»{«N», «S», «H»})\nsecond := append(common, «L»{«N»})\n_ = len(second)\norm.InsertMany(ctx, db, E.Table, first)", "ok"},
	{"row replaced through another variable", "rows := [][]orm.Assignment[Employee]{{«N»}}\nall := append(rows, «L»{«N», «S», «H»})\nall[0] = «L»{«N», «S», «H»}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"row changed in place", "rows := [][]orm.Assignment[Employee]{{«N», «S»}}\nrows[0] = append(rows[0], «H»)\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"row changed through range", "rows := [][]orm.Assignment[Employee]{{«N», «N», «N»}}\nfor _, row := range rows {\nrow[1], row[2] = «S», «H»\n}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"list changed through rows", "row := «L»{«N», «N», «N»}\nrows := [][]orm.Assignment[Employee]{row}\nrows[0][1], rows[0][2] = «S», «H»\norm.Insert(ctx, db, E.Table, row...)", "skip"},
	{"replaced rows", "rows := [][]orm.Assignment[Employee]{{«N»}}\nrows = [][]orm.Assignment[Employee]{{«N», «S», «H»}}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"overwritten row", "rows := [][]orm.Assignment[Employee]{{«N»}}\nrows[0] = «L»{«N», «S», «H»}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"overwritten appended row", "var rows [][]orm.Assignment[Employee]\nrows = append(rows, «L»{«N»})\nrows[0] = «L»{«N», «S», «H»}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"rows written twice", "rows := make([][]orm.Assignment[Employee], 1)\nrows[0] = «L»{«N»}\nrows[0] = «L»{«N», «S», «H»}\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"rows at constant indexes", "rows := make([][]orm.Assignment[Employee], 2)\nrows[0] = «L»{«N», «S», «H»}\nrows[1] = «L»{«N»}\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"type switch variable", "var value any = given\nswitch sets := value.(type) {\ncase «L»:\norm.Insert(ctx, db, E.Table, sets...)\n}", "skip"},
	{"rows of a type switch", "var value any = grid\nswitch rows := value.(type) {\ncase [][]orm.Assignment[Employee]:\norm.InsertMany(ctx, db, E.Table, rows)\n}", "skip"},
	{"rows declared again", "rows := [][]orm.Assignment[Employee]{«L»{«N»}}\nrows, again := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}, 1\n_ = again\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"rows grown with another variable", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nrows, again := append(rows, «L»{«N»}), 1\n_ = again\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"row in a condition", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\n}\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"row after the call", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\norm.InsertMany(ctx, db, E.Table, rows)\nrows = append(rows, «L»{«N»})\n_ = len(rows)", "ok"},
	{"row at an index after the call", "rows := make([][]orm.Assignment[Employee], 1)\norm.InsertMany(ctx, db, E.Table, rows)\nrows[0] = «L»{«N»}", "ok"},
	{"row before return", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\n_ = len(rows)\nreturn\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"row before panic", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\npanic(len(rows))\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"row before an exit", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\nos.Exit(len(rows))\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"row before a fatal log", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\nlog.Default().Fatal(len(rows))\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"rows read twice", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nall := [][]orm.Assignment[Employee]{}\nall = append(all, rows...)\nrows = append(rows, «L»{«N»})\nall = append(all, rows...)\norm.InsertMany(ctx, db, E.Table, all)", "Salary and HiredAt"},
	{"rows read before a row is added", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nall := append([][]orm.Assignment[Employee]{}, rows...)\nrows = append(rows, «L»{«N»})\n_ = len(rows)\norm.InsertMany(ctx, db, E.Table, all)", "ok"},
	{"rows of the call and of a later statement", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nmore := [][]orm.Assignment[Employee]{«L»{«N»}}\norm.InsertMany(ctx, db, E.Table, append(rows, more...))\nrows = append(rows, more...)\n_ = len(rows)", "Salary and HiredAt"},
	{"rows that hold each other", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nmore := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nfor flag {\nrows = append(rows, more...)\nmore = append(more, rows...)\nmore = append(more, «L»{«N», «S»})\n}\norm.InsertMany(ctx, db, E.Table, rows)", "HiredAt"},
	{"row before an exit that is given", "exit := func(exit func(int)) {\nif flag {\nexit = os.Exit\n}\nleave := exit\nrows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\nleave(1)\n}\norm.InsertMany(ctx, db, E.Table, rows)\n}\nexit(nil)", "Salary and HiredAt"},
	{"row before an exit under another name", "leave := (func(int))(os.Exit)\nrows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\nleave(1)\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"row before a function named panic", "panic := func(int) {}\nrows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\npanic(len(rows))\n}\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"row before a switch that returns", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\nswitch len(rows) {\ncase 1:\nreturn\ndefault:\nreturn\n}\n}\norm.InsertMany(ctx, db, E.Table, rows)", "ok"},
	{"row in the other branch", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif flag {\nrows = append(rows, «L»{«N»})\n} else if len(given) == 0 {\norm.InsertMany(ctx, db, E.Table, rows)\n}", "ok"},
	{"row in another case", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nswitch {\ncase flag:\nrows = append(rows, «L»{«N»})\nbreak\ncase len(given) == 0:\norm.InsertMany(ctx, db, E.Table, rows)\ndefault:\norm.InsertMany(ctx, db, E.Table, rows)\n}", "ok;ok"},
	{"row of the case before", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nswitch {\ncase flag:\nrows = append(rows, «L»{«N»})\nfallthrough\ndefault:\norm.InsertMany(ctx, db, E.Table, rows)\n}", "Salary and HiredAt"},
	{"row after a switch", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nswitch any(given).(type) {\ncase nil:\nrows = append(rows, «L»{«N»})\ndefault:\nreturn\n}\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"row in another choice", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nselect {\ncase <-ctx.Done():\nrows = append(rows, «L»{«N»})\ndefault:\norm.InsertMany(ctx, db, E.Table, rows)\n}", "ok"},
	{"row of the round before", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nfor i := 0; i < 3; i++ {\nif i == 1 {\norm.InsertMany(ctx, db, E.Table, rows)\ncontinue\n}\nrows = append(rows, «L»{«N»})\n}", "Salary and HiredAt"},
	{"rows of one round", "for {\nrows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\norm.InsertMany(ctx, db, E.Table, rows)\nrows = append(rows, «L»{«N»})\n_ = len(rows)\n}", "ok"},
	{"row before break", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nfor range 3 {\nif flag {\nrows = append(rows, «L»{«N»})\nbreak\n}\n}\norm.InsertMany(ctx, db, E.Table, rows)", "Salary and HiredAt"},
	{"row before a labelled jump", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nouter:\nfor {\nfor {\nrows = append(rows, «L»{«N»})\nif flag {\ncontinue outer\n}\nbreak outer\n}\norm.InsertMany(ctx, db, E.Table, rows)\n}", "ok"},
	{"row before goto", "rows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nagain:\norm.InsertMany(ctx, db, E.Table, rows)\nrows = append(rows, «L»{«N»})\nif flag {\ngoto again\n}", "Salary and HiredAt"},
	{"row before a closure", "var rows [][]orm.Assignment[Employee]\nrows = append(rows, «L»{«N»})\nfunc() {\norm.InsertMany(ctx, db, E.Table, rows)\n}()", "Salary and HiredAt"},
	{"row after a closure", "var rows [][]orm.Assignment[Employee]\nrows = append(rows, «L»{«N», «S», «H»})\nfunc() {\norm.InsertMany(ctx, db, E.Table, rows)\n}()\nrows = append(rows, «L»{«N»})\n_ = len(rows)", "ok"},
	{"row after a deferred closure", "var rows [][]orm.Assignment[Employee]\ndefer func() {\norm.InsertMany(ctx, db, E.Table, rows)\n}()\nrows = append(rows, «L»{«N»})", "skip"},
	{"row after a goroutine", "rows := make([][]orm.Assignment[Employee], 1)\ngo func() {\norm.InsertMany(ctx, db, E.Table, rows)\n}()\nrows[0] = «L»{«N»}", "skip"},
	{"row after a kept closure", "var rows [][]orm.Assignment[Employee]\nflush := func() {\norm.InsertMany(ctx, db, E.Table, rows)\n}\nrows = append(rows, «L»{«N»})\nflush()", "skip"},
	{"row after a closure passed on", "var rows [][]orm.Assignment[Employee]\nlater(func() {\norm.InsertMany(ctx, db, E.Table, rows)\n})\nrows = append(rows, «L»{«N»})", "skip"},
	{"row before a kept closure", "var rows [][]orm.Assignment[Employee]\nrows = append(rows, «L»{«N»})\nflush := func() {\nfunc() {\norm.InsertMany(ctx, db, E.Table, rows)\n}()\n}\nflush()", "Salary and HiredAt"},
	{"rows of a closure", "func() {\nrows := [][]orm.Assignment[Employee]{«L»{«N», «S», «H»}}\nif rows = append(rows, «L»{«N»}); len(rows) == 1 {\norm.InsertMany(ctx, db, E.Table, rows)\n}\n}()", "Salary and HiredAt"},
	{"injected function", "run := func(insert func(context.Context, database.Transactor, orm.Table[Employee, model.ID[Employee]], ...orm.Assignment[Employee]) (Employee, error)) {\nif flag {\ninsert = orm.Insert[Employee, model.ID[Employee]]\n}\ninsert(ctx, db, E.Table)\n}\nrun(nil)", "skip"},
	{"replaced set function", "set := orm.Set[Employee, string, string, string, orm.RequiredTextKind, orm.OrdinaryRole]\nif flag {\nset = nil\n}\norm.Insert(ctx, db, E.Table, set(E.Name, \"a\"), «S», «H»)", "skip"},
	{"held in a struct", "sets := «L»{«N», «N», «N»}\nholder := struct{ sets «L» }{sets: sets}\nholder.sets[1], holder.sets[2] = «S», «H»\norm.Insert(ctx, db, E.Table, sets...)", "skip"},
	{"rows passed on", "rows := [][]orm.Assignment[Employee]{{«N»}}\nfill(rows)\norm.InsertMany(ctx, db, E.Table, rows)", "skip"},
	{"parameter rows", "orm.InsertMany(ctx, db, E.Table, grid)", "skip"},
	{"one unreadable row", "orm.InsertMany(ctx, db, E.Table, [][]orm.Assignment[Employee]{{«N»}, build()})", "skip"},
	{"no rows", "orm.InsertMany(ctx, db, E.Table, nil)", "ok"},
	{"upsert", "orm.Upsert(ctx, db, E.Query(), orm.OnConflict[Employee]().DoNothing(), «N», «S»)", "HiredAt"},
	{"upsert many", "orm.UpsertMany(ctx, db, E.Query(), orm.OnConflict[Employee]().DoNothing(), [][]orm.Assignment[Employee]{{«N», «H»}})", "Salary"},
	{"lookup writes", "orm.FirstOrCreate(ctx, db, E.Query())\norm.CreateOrFirst(ctx, db, E.Query())", ""},
	{"hooks", "orm.Insert(ctx, db, Audits.Table)", "skip"},
	{"observer", "orm.Insert(ctx, db, Notes.Table)", "skip"},
	{"handwritten table", "orm.Insert(ctx, db, Ledgers.Table)", "skip"},
	{"generic table helper", "orm.Insert(ctx, db, Drafts.Table)", "skip"},
	{"table literal", "orm.Insert(ctx, db, Teams.Table, orm.Set(renamedTeams.Name, \"x\"))", "skip"},
	{"changed through a pointer", "orm.Insert(ctx, db, Crews.Table, orm.Set(Crews.Name, \"x\"))", "skip"},
	{"changed table", "orm.Insert(ctx, db, Moves.Table, orm.Set(Moves.From, \"x\"))", "skip"},
	{"generic function", "generic(ctx, db, E.Table)", ""},
}

const insertCasePreamble = `package app

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

var (
	_ = time.Now
	_ = log.Default
	_ = os.Exit
	_ model.ID[Employee]
	_ value.Nullable[int]
	_ = orm.Set[Employee, string, string, value.Nullable[string], orm.RequiredTextKind, orm.OrdinaryRole]
)

`

const insertShared = `
var shared []orm.Assignment[Employee]

func build() []orm.Assignment[Employee] { return nil }

func fill([][]orm.Assignment[Employee]) {}

func later(func()) {}

func generic[M any](ctx context.Context, db *database.DB, table orm.Table[M, model.ID[M]]) {
	orm.Insert(ctx, db, table)
}
`

func insertCaseSource(body string, i int) string {
	body = strings.NewReplacer(
		"«N»", `orm.Set(Employees.Name, "a")`,
		"«S»", `orm.Set(Employees.Salary, 1)`,
		"«H»", `orm.Set(Employees.HiredAt, time.Time{})`,
		"«L»", `[]orm.Assignment[Employee]`,
		"E.", `Employees.`,
		":= E\n", ":= Employees\n",
	).Replace(body)
	return insertCasePreamble + fmt.Sprintf("func insert%d(ctx context.Context, db *database.DB, flag bool, grid [][]orm.Assignment[Employee], given []orm.Assignment[Employee]) {\n%s\n}\n", i, body)
}

func insertModule(t *testing.T) (string, []*generate.AnalysisPackage, []*Analysis) {
	t.Helper()
	files := map[string]string{
		"models.go":   strings.ReplaceAll(insertModels, "§", "`"),
		"shared.go":   insertCasePreamble + insertShared,
		"own_test.go": "package app\n\nimport (\n\t\"testing\"\n\n\t\"github.com/weiloon1234/Foundry-Go/database/orm\"\n)\n\nfunc TestIncomplete(t *testing.T) { orm.Insert(t.Context(), nil, Employees.Table) }\n\nfunc observe[M any]() orm.Hooks[M] { return orm.Hooks[M]{} }\n",
	}
	for i, tc := range insertCases {
		files[fmt.Sprintf("case%d.go", i)] = insertCaseSource(tc.body, i)
	}
	dir := enumModule(t, files)
	pkgs, err := Load(t.Context(), dir, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	analyses, err := analyse(t.Context(), pkgs)
	if err != nil {
		t.Fatal(err)
	}
	return dir, pkgs, analyses
}

// describe writes the calls of one file in the form of insertCases.want.
func describe(calls insertCalls) string {
	result := make([]string, len(calls))
	for i, call := range calls {
		switch {
		case !call.compared:
			result[i] = "skip"
		case len(call.found) == 0:
			result[i] = "ok"
		default:
			var rows []string
			for _, d := range call.found {
				_, names, _ := strings.Cut(d.Problem, " required field")
				names, _, _ = strings.Cut(strings.TrimPrefix(names, "s"), ", so ")
				rows = append(rows, strings.TrimSpace(names))
			}
			result[i] = strings.Join(rows, "|")
		}
	}
	return strings.Join(result, ";")
}

func TestInsertIncomplete(t *testing.T) {
	_, pkgs, analyses := insertModule(t)
	load := func(string) (*generate.AnalysisPackage, error) { return nil, errors.New("not loaded") }
	calls := checkInserts(pkgs, analyses, load, func() ([]*generate.AnalysisPackage, []*Analysis, error) { return pkgs, analyses, nil })
	byFile := make(map[string]insertCalls)
	for _, call := range calls {
		name := filepath.Base(call.at.Filename)
		byFile[name] = append(byFile[name], call)
	}
	total := 0
	for i, tc := range insertCases {
		t.Run(tc.name, func(t *testing.T) {
			file := fmt.Sprintf("case%d.go", i)
			total += len(byFile[file])
			if got := describe(byFile[file]); got != tc.want {
				t.Fatalf("calls %q; want %q\n%v", got, tc.want, byFile[file].findings())
			}
		})
	}
	// Neither the test file nor the generic function has a judged call.
	if len(calls) != total {
		t.Fatalf("%d calls outside the cases", len(calls)-total)
	}
	t.Run("no module, no finding", func(t *testing.T) {
		got := checkInserts(pkgs, analyses, load, func() ([]*generate.AnalysisPackage, []*Analysis, error) {
			return nil, nil, errors.New("another package does not build")
		})
		if len(got.findings()) != 0 || got.compared() >= calls.compared() || len(got) != len(calls) {
			t.Fatalf("findings %v, %d of %d compared", got.findings(), got.compared(), len(got))
		}
	})
}

// The required fields of the rule are those that the ORM refuses an insert
// without. A driver that fails every statement shows that a complete insert gets
// past that check.
func TestInsertModelAgreesWithRuntime(t *testing.T) {
	models := []struct {
		name, key string
		// sets assigns each required field.
		fields, sets []string
	}{
		{"Employee", "ID", []string{"Name", "Salary", "HiredAt"}, []string{`orm.Set(Employees.Name, "a")`, `orm.Set(Employees.Salary, 1)`, `orm.Set(Employees.HiredAt, time.Unix(0, 0))`}},
		{"Country", "Code", []string{"Code", "Title"}, []string{`orm.Set(Countries.Key(), "MY")`, `orm.Set(Countries.Title, "x")`}},
		{"Counter", "ID", []string{"ID", "Total"}, []string{`orm.Set(Counters.ID, 1)`, `orm.Set(Counters.Total, 1)`}},
		{"Account", "ID", []string{"ID"}, []string{`orm.Set(Accounts.ID, "x")`}},
		{"Session", "ID", []string{"Token"}, []string{`orm.Set(Sessions.Token, "x")`}},
		{"Search", "ID", []string{"Query"}, []string{`orm.Set(Searches.Words, "x")`}},
	}
	var cases strings.Builder
	for _, m := range models {
		table := map[string]string{"Employee": "Employees", "Country": "Countries", "Counter": "Counters", "Account": "Accounts", "Session": "Sessions", "Search": "Searches"}[m.name]
		for omit := -1; omit < len(m.sets); omit++ {
			var sets []string
			column := ""
			for i, set := range m.sets {
				if i == omit {
					column = map[string]string{"HiredAt": "hired_at"}[m.fields[i]]
					if column == "" {
						column = strings.ToLower(m.fields[i])
					}
					continue
				}
				sets = append(sets, set)
			}
			fmt.Fprintf(&cases, "_, err = orm.Insert(t.Context(), db, %s.Table, %s)\ncheck(%q, err)\n", table, strings.Join(sets, ", "), column)
		}
	}
	dir := enumModule(t, map[string]string{
		"models.go": strings.ReplaceAll(insertModels, "§", "`"),
		"runtime_test.go": `package app

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

var reached = errors.New("statement reached the driver")

type fake struct{}

func (fake) Connect(context.Context) (driver.Conn, error) { return fake{}, nil }
func (fake) Driver() driver.Driver                        { return fake{} }
func (fake) Open(string) (driver.Conn, error)             { return fake{}, nil }
func (fake) Prepare(string) (driver.Stmt, error)          { return nil, reached }
func (fake) Close() error                                 { return nil }
func (fake) Begin() (driver.Tx, error)                    { return fake{}, nil }
func (fake) Commit() error                                { return nil }
func (fake) Rollback() error                              { return nil }
func (fake) Ping(context.Context) error                   { return nil }
func (fake) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, reached
}

func TestRequired(t *testing.T) {
	db, err := database.Open(t.Context(), database.Adapter{Connector: fake{}}, database.DefaultPoolConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	check := func(column string, err error) {
		t.Helper()
		if column == "" && !errors.Is(err, reached) || column != "" && (err == nil || !strings.Contains(err.Error(), "."+column)) {
			t.Errorf("without %q: %v", column, err)
		}
	}
	_ = time.Now
` + cases.String() + "}\n",
	})
	pkgs, err := Load(t.Context(), dir, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	pkg := distinctPackages(pkgs)[0]
	for _, m := range models {
		got, ok := pkg.InsertModel(m.name)
		if !ok || got.Key != m.key || got.Hooks || strings.Join(got.Required, ",") != strings.Join(m.fields, ",") {
			t.Errorf("%s: %+v, %t; want %v", m.name, got, ok, m.fields)
		}
	}
	if got, ok := pkg.InsertModel("Audit"); !ok || !got.Hooks {
		t.Errorf("Audit: %+v, %t", got, ok)
	}
	if _, ok := pkg.InsertModel("fake"); ok {
		t.Error("a struct without a directive is a model")
	}
	runModuleTest(t, dir)
}

// A run over a part of the module reads the model as a dependency, and asks the
// whole module before it reports: the observer stands in a package left out.
func TestInsertIncompleteThroughCheck(t *testing.T) {
	dir := enumModule(t, map[string]string{"models.go": `package app

import "github.com/weiloon1234/Foundry-Go/model"

//foundry:model table=employees var=Employees key=ID
type Employee struct {
	ID     model.ID[Employee]
	Name   string
	Salary int
}

//foundry:model table=notes var=Notes key=ID
type Note struct {
	ID   model.ID[Note]
	Text string
}
`})
	for name, source := range map[string]string{
		"users/users.go": `package users

import (
	"context"

	app "` + enumModulePath + `"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

func Create(ctx context.Context, db *database.DB) error {
	if _, err := orm.Insert(ctx, db, app.Employees.Table, orm.Set(app.Employees.Name, "a")); err != nil {
		return err
	}
	_, err := orm.Insert(ctx, db, app.Notes.Table)
	return err
}
`,
		"audit/audit.go": `package audit

import (
	app "` + enumModulePath + `"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

func Notes() orm.Hooks[app.Note] { return orm.Hooks[app.Note]{} }
`,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{"./...", "./users"} {
		t.Run(pattern, func(t *testing.T) {
			report, err := Check(t.Context(), dir, []string{pattern})
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Findings) != 1 || report.Inserts != 2 || report.InsertsCompared != 1 {
				t.Fatalf("%d of %d compared: %v", report.InsertsCompared, report.Inserts, report.Findings)
			}
			const want = "[insert-incomplete] orm.Insert of Employee: omits the required field Salary, so it fails each time it runs; add orm.Set for it, or declare default=database for a field that the database fills. Foundry guide: model-writes#recipe-write-models"
			got := report.Findings[0]
			if !strings.HasSuffix(got.String(), want) || got.Line != 12 || filepath.Base(got.Path) != "users.go" {
				t.Fatalf("finding %s", got)
			}
		})
	}
}

// runModuleTest runs the tests of a generated module.
func runModuleTest(t *testing.T, dir string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-p", "4", ".")
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
