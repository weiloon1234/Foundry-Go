package modelcheck

import (
	"go/ast"
	"go/token"
	"slices"
)

// flow is the order in which the statements of one function can run. A statement
// with a body stands for its own expressions. An outer statement, such as a block
// or a label, is not in it.
type flow struct {
	// before holds for each statement those that can run just before it.
	before  map[ast.Node][]ast.Node
	known   map[ast.Node]bool
	targets []flowTarget
	labels  map[string]ast.Node
	jumps   []*ast.BranchStmt // each goto
	// ends reports a statement after which nothing in the function runs.
	ends func(ast.Stmt) bool
}

// flowTarget says where break, continue and fallthrough go.
type flowTarget struct {
	label             string
	next, again, fall ast.Node
}

func newFlow(body *ast.BlockStmt, ends func(ast.Stmt) bool) *flow {
	f := &flow{before: make(map[ast.Node][]ast.Node), known: make(map[ast.Node]bool), labels: make(map[string]ast.Node), ends: ends}
	f.list(body.List, nil)
	for _, jump := range f.jumps {
		f.goes(jump, f.labels[jump.Label.Name])
	}
	return f
}

// reaching is the statements after which read can run. Those before declaration
// are left out: what they write is not in the variable that it declares anew.
func (f *flow) reaching(read, declaration ast.Node) map[ast.Node]bool {
	result := make(map[ast.Node]bool)
	for todo := []ast.Node{read}; len(todo) != 0; {
		last := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, n := range f.before[last] {
			if !result[n] {
				result[n] = true
				if n != declaration {
					todo = append(todo, n)
				}
			}
		}
	}
	return result
}

// goes records that to can run just after from. The end of the function is nil.
func (f *flow) goes(from, to ast.Node) {
	f.known[from] = true
	if to != nil {
		f.before[to] = append(f.before[to], from)
	}
}

// list adds statements that go on to after, and returns where they start.
func (f *flow) list(list []ast.Stmt, after ast.Node) ast.Node {
	for _, statement := range slices.Backward(list) {
		after = f.statement(statement, "", after)
	}
	return after
}

// first adds the optional init or post statement that goes on to s.
func (f *flow) first(statement ast.Stmt, s ast.Node) ast.Node {
	if statement == nil {
		return s
	}
	return f.statement(statement, "", s)
}

// statement adds a statement that goes on to after, and returns where it starts.
func (f *flow) statement(statement ast.Stmt, label string, after ast.Node) ast.Node {
	switch s := statement.(type) {
	case *ast.BlockStmt:
		return f.list(s.List, after)
	case *ast.LabeledStmt:
		f.labels[s.Label.Name] = f.statement(s.Stmt, s.Label.Name, after)
		return f.labels[s.Label.Name]
	case *ast.IfStmt:
		f.goes(s, f.list(s.Body.List, after))
		if s.Else != nil {
			f.goes(s, f.statement(s.Else, "", after))
		} else {
			f.goes(s, after)
		}
		return f.first(s.Init, s)
	case *ast.ForStmt:
		if s.Cond != nil {
			f.goes(s, after)
		}
		f.loop(s, s.Body, flowTarget{label: label, next: after, again: f.first(s.Post, s)})
		return f.first(s.Init, s)
	case *ast.RangeStmt:
		f.goes(s, after)
		f.loop(s, s.Body, flowTarget{label: label, next: after, again: s})
	case *ast.SwitchStmt:
		f.clauses(s, s.Body, label, after)
		return f.first(s.Init, s)
	case *ast.TypeSwitchStmt:
		f.clauses(s, s.Body, label, after)
		return f.first(s.Init, s)
	case *ast.SelectStmt:
		f.clauses(s, s.Body, label, after)
	case *ast.BranchStmt:
		f.branch(s)
	case *ast.ReturnStmt:
		f.goes(s, nil)
	default:
		if f.ends(statement) {
			after = nil
		}
		f.goes(s, after)
	}
	return statement
}

func (f *flow) loop(s ast.Stmt, body *ast.BlockStmt, target flowTarget) {
	f.targets = append(f.targets, target)
	f.goes(s, f.list(body.List, target.again))
	f.targets = f.targets[:len(f.targets)-1]
}

// clauses adds the bodies of a switch or a select. The last is read first, because
// the one before it can fall through to it.
func (f *flow) clauses(s ast.Stmt, body *ast.BlockStmt, label string, after ast.Node) {
	f.targets = append(f.targets, flowTarget{label: label, next: after})
	target := len(f.targets) - 1
	_, complete := s.(*ast.SelectStmt)
	for _, clause := range slices.Backward(body.List) {
		var list []ast.Stmt
		switch c := clause.(type) {
		case *ast.CaseClause:
			list, complete = c.Body, complete || c.List == nil
		case *ast.CommClause:
			list = c.Body
		}
		start := f.list(list, after)
		f.goes(s, start)
		f.targets[target].fall = start
	}
	f.targets = f.targets[:target]
	if !complete {
		f.goes(s, after)
	}
}

func (f *flow) branch(s *ast.BranchStmt) {
	f.known[s] = true
	if s.Tok == token.GOTO {
		f.jumps = append(f.jumps, s)
		return
	}
	for _, target := range slices.Backward(f.targets) {
		if s.Label != nil && s.Label.Name != target.label || s.Tok == token.CONTINUE && target.again == nil {
			continue
		}
		switch s.Tok {
		case token.BREAK:
			f.goes(s, target.next)
		case token.CONTINUE:
			f.goes(s, target.again)
		case token.FALLTHROUGH:
			f.goes(s, target.fall)
		}
		return
	}
}
