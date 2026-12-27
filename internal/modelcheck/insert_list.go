package modelcheck

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"

	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

// declarationBody indexes one top-level declaration, so that every use of a local
// variable can be judged by where it stands.
type declarationBody struct {
	parents map[ast.Node]ast.Node
	uses    map[types.Object][]*ast.Ident
	// declared holds the identifier that declares each variable. The variable of a
	// type switch has none, so its value is unknown.
	declared map[types.Object]*ast.Ident
	// only and flows remember the results of listReader.onlyValue and newFlow.
	only  map[types.Object]ast.Expr
	flows map[ast.Node]*flow
}

func (a *Analysis) declarationBody(decl ast.Decl) *declarationBody {
	body := &declarationBody{parents: make(map[ast.Node]ast.Node), uses: make(map[types.Object][]*ast.Ident), declared: make(map[types.Object]*ast.Ident), only: make(map[types.Object]ast.Expr), flows: make(map[ast.Node]*flow)}
	var stack []ast.Node
	ast.Inspect(decl, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) != 0 {
			body.parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		if ident, ok := n.(*ast.Ident); ok {
			if object := a.Info.ObjectOf(ident); object != nil {
				body.uses[object] = append(body.uses[object], ident)
				if a.Info.Defs[ident] == object {
					body.declared[object] = ident
				}
			}
		}
		return true
	})
	return body
}

// parent is the node that holds n, seen through parentheses and the key of a
// composite literal element, together with the child of it that leads to n.
func (b *declarationBody) parent(n ast.Node) (parent, child ast.Node) {
	child, parent = n, b.parents[n]
	for {
		switch p := parent.(type) {
		case *ast.ParenExpr:
		case *ast.KeyValueExpr:
			if p.Value != child {
				return parent, child
			}
		default:
			return parent, child
		}
		child, parent = parent, b.parents[parent]
	}
}

// local reports a variable that no code outside the declaration can reach by name.
func (b *declarationBody) local(object types.Object) bool {
	v, ok := object.(*types.Var)
	return ok && b.declared[object] != nil && !v.IsField() && v.Pkg() != nil && v.Parent() != v.Pkg().Scope()
}

// writtenByClosure reports that ident stands in a function literal which does not
// declare its variable.
func (b *declarationBody) writtenByClosure(ident *ast.Ident, object types.Object) bool {
	return b.function(ident) != b.function(b.declared[object])
}

// function is the innermost function that holds n.
func (b *declarationBody) function(n ast.Node) ast.Node {
	for ; n != nil; n = b.parents[n] {
		switch n.(type) {
		case *ast.FuncLit, *ast.FuncDecl:
			return n
		}
	}
	return nil
}

// late reports a read in a function literal that is not called where it stands, so
// that it can run after a statement which follows the one that holds it.
func (b *declarationBody) late(read, function ast.Node) bool {
	for literal := b.function(read); literal != nil && literal != function; literal = b.function(b.parents[literal]) {
		parent, child := b.parent(literal)
		call, ok := parent.(*ast.CallExpr)
		if !ok || call.Fun != child {
			return true
		}
		switch b.parents[call].(type) {
		case *ast.DeferStmt, *ast.GoStmt:
			return true
		}
	}
	return false
}

// listReader reads which fields the assignments of one call may hold. Each method
// returns false for what it cannot read; the fields it collects are every field
// that any statement could put in the list.
type listReader struct {
	a     *Analysis
	body  *declarationBody
	key   modelKey
	model generate.InsertModel
	// fields is the list being read; seen guards the variables it goes through.
	fields map[string]bool
	seen   map[types.Object]bool
}

// assignedList is what one list or row may assign, and where it is reported.
type assignedList struct {
	at     token.Pos
	fields map[string]bool
}

// reach is what a local variable can hold where it is read.
type reach struct {
	// writes are the statements that can run before the read.
	writes map[ast.Node]bool
	// late says that the read can also follow a statement that is not one of them.
	late bool
}

// unknown reports a write that the read may or may not see.
func (r reach) unknown(write ast.Node) bool { return r.late && !r.writes[write] }

// reaching is the reach of a read. Without a read no write counts.
func (r *listReader) reaching(read ast.Node, object types.Object) reach {
	if read == nil {
		return reach{}
	}
	function := r.body.function(r.body.declared[object])
	order := r.body.flows[function]
	if order == nil {
		switch f := function.(type) {
		case *ast.FuncLit:
			order = newFlow(f.Body, r.ends)
		case *ast.FuncDecl:
			order = newFlow(f.Body, r.ends)
		default:
			return reach{late: true}
		}
		r.body.flows[function] = order
	}
	statement := func(n ast.Node) ast.Node {
		for n != nil && !order.known[n] {
			n = r.body.parents[n]
		}
		return n
	}
	return reach{order.reaching(statement(read), statement(r.body.declared[object])), r.body.late(read, function)}
}

// endings are the functions of the standard library that do not return.
var endings = map[string]bool{
	"os.Exit": true, "runtime.Goexit": true,
	"log.Fatal": true, "log.Fatalf": true, "log.Fatalln": true, "log.Panic": true, "log.Panicf": true, "log.Panicln": true,
	"testing.Fatal": true, "testing.Fatalf": true, "testing.FailNow": true, "testing.Skip": true, "testing.Skipf": true, "testing.SkipNow": true,
}

// ends reports a statement after which nothing in its function runs, except what
// is deferred.
func (r *listReader) ends(statement ast.Stmt) bool {
	s, ok := statement.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := unparen(s.X).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn := r.a.Function(call.Fun)
	return r.builtin(call) == "panic" || fn != nil && fn.Pkg() != nil && endings[fn.Pkg().Path()+"."+fn.Name()] && r.fixed(call.Fun)
}

// fixed reports a function expression that always calls what it names: a parameter,
// or a variable that is written again, could hold another function.
func (r *listReader) fixed(function ast.Expr) bool {
	switch e := unparen(function).(type) {
	case *ast.CallExpr:
		return r.fixed(e.Args[0]) // a conversion
	case *ast.Ident:
		if object, variable := r.a.Info.ObjectOf(e).(*types.Var); variable {
			value, ok := r.onlyValue(object)
			return ok && r.fixed(value)
		}
	}
	return true
}

// lists reads the single list of a call, or each of its rows.
func (r *listReader) lists(call *ast.CallExpr, spec insertFunction) ([]assignedList, bool) {
	if len(call.Args) < spec.at {
		return nil, false // another call supplies every argument
	}
	if spec.rows {
		return r.rowLists(call, spec)
	}
	r.start()
	if call.Ellipsis.IsValid() {
		if !r.list(call.Args[len(call.Args)-1]) {
			return nil, false
		}
	} else {
		for _, element := range call.Args[spec.at:] {
			if !r.assignment(element) {
				return nil, false
			}
		}
	}
	return []assignedList{{call.Pos(), r.fields}}, true
}

func (r *listReader) rowLists(call *ast.CallExpr, spec insertFunction) ([]assignedList, bool) {
	if len(call.Args) <= spec.at {
		return nil, false
	}
	rows := newRowSet()
	// An index could overwrite a row of another value, which then is never sent.
	if !r.rows(call.Args[spec.at], rows) || rows.appended && len(rows.indexes) != 0 || !distinct(rows.indexes) {
		return nil, false
	}
	var result []assignedList
	for _, row := range rows.rows {
		r.start()
		if !r.list(row) {
			return nil, false
		}
		result = append(result, assignedList{row.Pos(), r.fields})
	}
	return result, true
}

func (r *listReader) start() {
	r.fields, r.seen = make(map[string]bool), make(map[types.Object]bool)
}

// assignment reads orm.Set, orm.SetNull or orm.SetNullable of a readable handle.
func (r *listReader) assignment(expr ast.Expr) bool {
	call, ok := unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	switch fn := r.a.Function(call.Fun); {
	case fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != ormPath || fn.Signature().Recv() != nil || !r.fixed(call.Fun):
		return false
	case fn.Name() != "Set" && fn.Name() != "SetNull" && fn.Name() != "SetNullable":
		return false
	}
	field, ok := r.handle(call.Args[0], make(map[types.Object]bool))
	if ok {
		r.fields[field] = true
	}
	return ok
}

// handle is the field that a column handle binds.
func (r *listReader) handle(expr ast.Expr, seen map[types.Object]bool) (string, bool) {
	switch e := unparen(expr).(type) {
	case *ast.SelectorExpr:
		return r.member(e)
	case *ast.CallExpr:
		fn := r.a.Function(e.Fun)
		if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != ormPath {
			return "", false
		}
		if receiver := fn.Signature().Recv(); receiver != nil {
			_, table := isORMTable(receiver.Type())
			return r.model.Key, table && fn.Name() == "Key"
		}
		if (fn.Name() == "NumberKey" || fn.Name() == "TextKey") && len(e.Args) == 1 {
			field, ok := r.handle(e.Args[0], seen)
			return field, ok && field == r.model.Key
		}
	case *ast.Ident:
		object := r.a.Info.ObjectOf(e)
		if value, ok := r.onlyValue(object); ok && !seen[object] {
			seen[object] = true
			return r.handle(value, seen)
		}
	}
	return "", false
}

// member reads a field of the generated table of the model.
func (r *listReader) member(selector *ast.SelectorExpr) (string, bool) {
	selection := r.a.Info.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
		return "", false
	}
	receiver := types.Unalias(selection.Recv())
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = types.Unalias(pointer.Elem())
	}
	if table, ok := keyOfModel(receiver); !ok || table != (modelKey{r.key.path, r.key.name + "Table"}) {
		return "", false
	}
	field, ok := r.model.Members[selection.Obj().Name()]
	return field, ok
}

// onlyValue is the value of a local variable that its declaration alone writes and
// whose address is never taken.
func (r *listReader) onlyValue(object types.Object) (ast.Expr, bool) {
	value, known := r.body.only[object]
	if !known {
		value, _ = r.readOnlyValue(object)
		r.body.only[object] = value
	}
	return value, value != nil
}

func (r *listReader) readOnlyValue(object types.Object) (ast.Expr, bool) {
	if object == nil || !r.body.local(object) || len(r.a.aliases[object]) != 1 {
		return nil, false
	}
	for _, ident := range r.body.uses[object] {
		parent, child := r.body.parent(ident)
		declares := r.a.Info.Defs[ident] == object
		switch p := parent.(type) {
		case *ast.ValueSpec:
		case *ast.AssignStmt:
			if !declares && assignedAt(p.Lhs, child) >= 0 {
				return nil, false
			}
		case *ast.UnaryExpr:
			if p.Op == token.AND {
				return nil, false
			}
		case *ast.RangeStmt:
			if p.Key == child || p.Value == child {
				return nil, false
			}
		default:
			if declares {
				return nil, false // a parameter or a result
			}
		}
	}
	return r.a.aliases[object][0], true
}

func assignedAt(expressions []ast.Expr, child ast.Node) int {
	for i, expr := range expressions {
		if expr == child {
			return i
		}
	}
	return -1
}

func (r *listReader) builtin(call *ast.CallExpr) string {
	if ident, ok := unparen(call.Fun).(*ast.Ident); ok {
		if builtin, ok := r.a.Info.Uses[ident].(*types.Builtin); ok {
			return builtin.Name()
		}
	}
	return ""
}

// list reads an expression of type []orm.Assignment[M].
func (r *listReader) list(expr ast.Expr) bool {
	switch e := unparen(expr).(type) {
	case *ast.CompositeLit:
		for _, element := range e.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if !r.assignment(element) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		switch r.builtin(e) {
		case "make":
			return true
		case "append":
			if !r.list(e.Args[0]) {
				return false
			}
			if e.Ellipsis.IsValid() {
				return r.list(e.Args[1])
			}
			for _, element := range e.Args[1:] {
				if !r.assignment(element) {
					return false
				}
			}
			return true
		}
	case *ast.Ident:
		if r.a.Info.Types[e].IsNil() {
			return true
		}
		return r.variable(r.a.Info.ObjectOf(e))
	}
	return false
}

// variable reads every value of a local list variable, and fails when any use of
// it could change the list in a way that is not read.
func (r *listReader) variable(object types.Object) bool {
	if object == nil || !r.body.local(object) {
		return false
	}
	if r.seen[object] {
		return true
	}
	r.seen[object] = true
	for _, ident := range r.body.uses[object] {
		if !r.listUse(ident, object) {
			return false
		}
	}
	return true
}

func (r *listReader) listUse(ident *ast.Ident, object types.Object) bool {
	parent, child := r.body.parent(ident)
	switch p := parent.(type) {
	case *ast.ValueSpec:
		for i, name := range p.Names {
			if name == ident {
				return len(p.Values) == 0 || len(p.Values) == len(p.Names) && r.list(p.Values[i])
			}
		}
	case *ast.AssignStmt:
		if i := assignedAt(p.Lhs, child); i >= 0 {
			return (p.Tok == token.DEFINE || p.Tok == token.ASSIGN) && len(p.Lhs) == len(p.Rhs) && !r.body.writtenByClosure(ident, object) && r.list(p.Rhs[i])
		}
		// rows[i] = list: the list is now a row, so those rows must be readable.
		if i := assignedAt(p.Rhs, child); i >= 0 && len(p.Lhs) == len(p.Rhs) {
			if index, ok := unparen(p.Lhs[i]).(*ast.IndexExpr); ok {
				return r.readableRows(index.X)
			}
		}
	case *ast.CompositeLit:
		return r.readableRows(p)
	case *ast.RangeStmt:
		return p.X == child
	case *ast.CallExpr:
		last := p.Args[len(p.Args)-1] == child
		switch r.builtin(p) {
		case "len", "cap":
			return true
		case "append":
			if p.Args[0] == child {
				// The result may share the storage of the list, so it is read with it.
				target, ok := r.target(p)
				return ok && r.variable(target)
			}
			if p.Ellipsis.IsValid() {
				return last
			}
			return r.readableRows(p)
		}
		_, spec, ok := r.a.judgedCall(p)
		return ok && !spec.rows && last && p.Ellipsis.IsValid()
	}
	return false
}

// target is the variable that the value of expr is assigned to.
func (r *listReader) target(expr ast.Expr) (types.Object, bool) {
	parent, child := r.body.parent(expr)
	var name ast.Expr
	switch p := parent.(type) {
	case *ast.AssignStmt:
		if i := assignedAt(p.Rhs, child); i >= 0 && len(p.Lhs) == len(p.Rhs) {
			name = p.Lhs[i]
		}
	case *ast.ValueSpec:
		if i := assignedAt(p.Values, child); i >= 0 && len(p.Values) == len(p.Names) {
			name = p.Names[i]
		}
	}
	ident, ok := name.(*ast.Ident)
	if !ok {
		return nil, false
	}
	object := r.a.Info.ObjectOf(ident)
	return object, object != nil
}

// rowRead is one read of a rows variable. The rows that it can hold there are not
// those of a later read. Rows that are not of the call are read on their own.
type rowRead struct {
	object types.Object
	read   ast.Node
	others bool
}

// rowSet collects the expressions that become rows of one call.
type rowSet struct {
	rows  []ast.Expr
	added map[ast.Expr]bool
	seen  map[rowRead]bool
	// other says that the rows are not those of the call.
	other bool
	// appended says a literal or an append holds a row; indexes are the i of
	// each rows[i] = row.
	appended bool
	indexes  []constant.Value
}

func newRowSet() *rowSet {
	return &rowSet{seen: make(map[rowRead]bool), added: make(map[ast.Expr]bool)}
}

// distinct reports that no rows[i] = row can replace the row of another: there is
// one such statement, or every i is a different constant.
func distinct(indexes []constant.Value) bool {
	if len(indexes) < 2 {
		return true
	}
	seen := make(map[string]bool, len(indexes))
	for _, index := range indexes {
		if index == nil || seen[index.ExactString()] {
			return false
		}
		seen[index.ExactString()] = true
	}
	return true
}

// others collects rows that are not those of the call.
func (s *rowSet) others() *rowSet {
	return &rowSet{seen: s.seen, added: make(map[ast.Expr]bool), other: true}
}

func (s *rowSet) add(row ast.Expr) {
	if !s.added[row] {
		s.added[row] = true
		s.rows = append(s.rows, row)
	}
}

// readableRows reports that expr, which holds rows, goes only where rows are not
// changed in place.
func (r *listReader) readableRows(expr ast.Expr) bool {
	rows := newRowSet()
	if ident, ok := unparen(expr).(*ast.Ident); ok {
		return r.rowVariable(r.a.Info.ObjectOf(ident), nil, rows)
	}
	return r.rowsFlow(expr, rows)
}

// rowsFlow follows the value of a rows expression to the call or the variable
// that receives it. The rows that such a variable adds are not those of the call
// being read, but an index on it could replace one of them.
func (r *listReader) rowsFlow(expr ast.Expr, rows *rowSet) bool {
	if call, ok := r.body.parents[expr].(*ast.CallExpr); ok {
		if r.builtin(call) == "append" {
			return r.rowsFlow(call, rows)
		}
		_, spec, ok := r.a.judgedCall(call)
		return ok && spec.rows
	}
	target, ok := r.target(expr)
	added := rows.others()
	return ok && r.rowVariable(target, nil, added) && len(added.indexes) == 0
}

// rows reads an expression of type [][]orm.Assignment[M].
func (r *listReader) rows(expr ast.Expr, rows *rowSet) bool {
	switch e := unparen(expr).(type) {
	case *ast.CompositeLit:
		for _, element := range e.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			rows.add(element)
			rows.appended = true
		}
		return true
	case *ast.CallExpr:
		switch r.builtin(e) {
		case "make":
			return true
		case "append":
			return r.rows(e.Args[0], rows) && r.appendedRows(e, rows)
		}
	case *ast.Ident:
		if r.a.Info.Types[e].IsNil() {
			return true
		}
		return r.rowVariable(r.a.Info.ObjectOf(e), e, rows)
	}
	return false
}

// appendedRows reads the rows that an append adds.
func (r *listReader) appendedRows(call *ast.CallExpr, rows *rowSet) bool {
	if call.Ellipsis.IsValid() {
		return r.rows(call.Args[1], rows)
	}
	for _, row := range call.Args[1:] {
		rows.add(row)
		rows.appended = true
	}
	return true
}

// rowVariable collects the rows that a local rows variable can hold where read
// reads it; without a read it only looks at how the variable is used. A variable
// that is replaced, or a row that is changed in place, makes it unreadable: a row
// that never reaches the call must not be judged.
func (r *listReader) rowVariable(object types.Object, read ast.Node, rows *rowSet) bool {
	if object == nil || !r.body.local(object) {
		return false
	}
	visit := rowRead{object, read, rows.other}
	if rows.seen[visit] {
		return true
	}
	rows.seen[visit] = true
	seen := r.reaching(read, object)
	for _, ident := range r.body.uses[object] {
		if !r.rowUse(ident, object, seen, rows) {
			return false
		}
	}
	return true
}

func (r *listReader) rowUse(ident *ast.Ident, object types.Object, seen reach, rows *rowSet) bool {
	parent, child := r.body.parent(ident)
	switch p := parent.(type) {
	case *ast.ValueSpec:
		for i, name := range p.Names {
			if name == ident {
				return len(p.Values) == 0 || len(p.Values) == len(p.Names) && r.rows(p.Values[i], rows)
			}
		}
	case *ast.AssignStmt:
		i := assignedAt(p.Lhs, child)
		if i < 0 || len(p.Lhs) != len(p.Rhs) || r.body.writtenByClosure(ident, object) || seen.unknown(p) {
			return false
		}
		if !seen.writes[p] {
			rows = rows.others()
		}
		if call := r.grows(p.Rhs[i], object); call != nil {
			return r.appendedRows(call, rows) // the rows before them come from the other writes
		}
		return r.a.Info.Defs[ident] == object && r.rows(p.Rhs[i], rows)
	case *ast.IndexExpr:
		assign, row := r.indexedRow(p, ident, object)
		if row == nil || seen.unknown(assign) {
			return false
		}
		if seen.writes[assign] {
			rows.add(row)
		}
		rows.indexes = append(rows.indexes, r.a.Info.Types[p.Index].Value)
		return true
	case *ast.RangeStmt:
		value, ok := p.Value.(*ast.Ident)
		return p.X == child && (p.Value == nil || ok && value.Name == "_")
	case *ast.CallExpr:
		switch r.builtin(p) {
		case "len", "cap":
			return true
		case "append":
			return r.rowsFlow(p, rows)
		}
		_, spec, ok := r.a.judgedCall(p)
		return ok && spec.rows
	}
	return false
}

// grows is expr when it is append(object, ...), or nil.
func (r *listReader) grows(expr ast.Expr, object types.Object) *ast.CallExpr {
	call, ok := unparen(expr).(*ast.CallExpr)
	if !ok || r.builtin(call) != "append" {
		return nil
	}
	if ident, ok := unparen(call.Args[0]).(*ast.Ident); !ok || r.a.Info.ObjectOf(ident) != object {
		return nil
	}
	return call
}

// indexedRow is row in rows[i] = row, the only readable use of an index, or nil.
func (r *listReader) indexedRow(index *ast.IndexExpr, ident *ast.Ident, object types.Object) (*ast.AssignStmt, ast.Expr) {
	parent, child := r.body.parent(index)
	assign, ok := parent.(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != len(assign.Rhs) || r.body.writtenByClosure(ident, object) {
		return nil, nil
	}
	i := assignedAt(assign.Lhs, child)
	if i < 0 {
		return nil, nil
	}
	return assign, assign.Rhs[i]
}
