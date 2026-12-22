package querycore

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// refuseAssignment names the column. Only declaration names enter the message,
// never an assigned value.
func (q QueryCore) refuseAssignment(reason string, a MutationAssignment) error {
	return safeerror.NewFault(fault.Invalid, reason+q.Table+"."+a.Field.Column)
}

func (q QueryCore) ValidateMutationShape(kind MutationKind, assignments []MutationAssignment, c *Compiler) (map[string]MutationAssignment, error) {
	kind = kind.SqlKind()
	// The loop stops at the first undeclared or repeated column, so it is bounded by the declaration.
	assigned := make(map[string]MutationAssignment, min(len(assignments), len(c.Columns)))
	for _, a := range assignments {
		if err := a.Field.Validate(q.Table); err != nil {
			return nil, err
		}
		_, declared := c.Columns[a.Field.Column]
		_, repeated := assigned[a.Field.Column]
		if !declared {
			return nil, q.refuseAssignment("mutation assigns an undeclared column: ", a)
		}
		if repeated {
			return nil, q.refuseAssignment("mutation assigns a column more than once: ", a)
		}
		if a.Bind == nil {
			return nil, q.refuseAssignment("mutation has an invalid assignment: ", a)
		}
		if kind != InsertModel && a.Field.Column == q.Model.Primary {
			return nil, safeerror.NewFault(fault.Invalid, "model primary keys cannot be patched")
		}
		assigned[a.Field.Column] = a
	}
	if kind == DeleteModel && len(assigned) != 0 {
		return nil, safeerror.NewFault(fault.Invalid, "model deletion cannot assign fields")
	}
	return assigned, nil
}

func (q QueryCore) ValidateMutation(kind MutationKind, assignments []MutationAssignment, c *Compiler) (map[string]MutationAssignment, error) {
	kind = kind.SqlKind()
	assigned, err := q.ValidateMutationShape(kind, assignments, c)
	if err != nil {
		return nil, err
	}
	if kind == InsertModel {
		if err := q.RequireInsertFields(func(name string) bool { _, set := assigned[name]; return set }); err != nil {
			return nil, err
		}
	}
	if kind == UpdateModel && len(assigned) == 0 {
		return nil, safeerror.NewFault(fault.Invalid, "model update requires at least one assigned field")
	}
	return assigned, nil
}

// ValidateAdjustment checks the target before a write acquires resources or samples time.
func (q QueryCore) ValidateAdjustment(a *Adjustment, c *Compiler, assigned map[string]MutationAssignment) error {
	if q.Model.Timestamps != nil && a.Field.Column == q.Model.Timestamps.Updated {
		return safeerror.NewFault(fault.Invalid, "numeric adjustment cannot target a managed update timestamp")
	}
	if err := a.Field.Validate(q.Table); err != nil {
		return err
	}
	_, declared := c.Columns[a.Field.Column]
	refuse := func(reason string) error {
		return safeerror.NewFault(fault.Invalid, reason+q.Table+"."+a.Field.Column)
	}
	if !declared {
		return refuse("numeric adjustment targets an undeclared column: ")
	}
	if _, repeated := assigned[a.Field.Column]; repeated {
		return refuse("mutation assigns a column more than once: ")
	}
	if a.Field.Column == q.Model.Primary || a.Bind == nil {
		return refuse("numeric adjustment requires a non-key field: ")
	}
	return nil
}

func (q QueryCore) adjustmentValue(a *Adjustment, c *Compiler) (string, error) {
	column := c.Columns[a.Field.Column]
	bound, err := a.Bind()
	if err != nil {
		return "", err
	}
	if bound == nil {
		return "", safeerror.NewFault(fault.Invalid, "numeric adjustment requires a non-NULL delta")
	}
	parameter, err := c.Parameter(bound)
	if err != nil {
		return "", err
	}
	op := " + "
	if a.Subtract {
		op = " - "
	}
	return Quoted(column.Name) + op + parameter, nil
}

func (q QueryCore) CompileMutation(c Compiler, node SelectNode, kind MutationKind, assignments []MutationAssignment, assigned map[string]MutationAssignment, adjust *Adjustment, countOnly bool) (Statement, error) {
	c.BeginStatement(q.ScopeContext)
	prefix, err := c.CompileCTEs(node)
	if err != nil {
		return Statement{}, err
	}
	count := len(assigned)
	if adjust != nil {
		if err := q.ValidateAdjustment(adjust, &c, assigned); err != nil {
			return Statement{}, err
		}
		count++
	}
	sets, err := compileUpdateSet(q.Model.Columns, count, func(column Column) (string, bool, error) {
		if adjust != nil && adjust.Field.Column == column.Name {
			expression, err := q.adjustmentValue(adjust, &c)
			return expression, true, err
		}
		assignment, present := assigned[column.Name]
		if !present {
			return "", false, nil
		}
		expression, err := c.AssignmentParameter(column.Name, assignment.Bind)
		return expression, true, err
	})
	if err != nil {
		return Statement{}, err
	}
	var sql strings.Builder
	sql.WriteString(prefix)
	switch kind.SqlKind() {
	case UpdateModel:
		sql.WriteString("UPDATE " + QuotedTable(q.Table) + " SET " + sets)
	case DeleteModel:
		sql.WriteString("DELETE FROM " + QuotedTable(q.Table))
	default:
		return Statement{}, safeerror.NewFault(fault.Invalid, "invalid model mutation kind")
	}
	if err := c.Where(&sql, q.EffectivePredicates()); err != nil {
		return Statement{}, err
	}
	if !countOnly {
		sql.WriteString(" RETURNING " + SelectedColumns(q.Table, q.Model.Columns))
	}
	return c.Statement(sql.String()), nil
}

func (q QueryCore) CompileInsert(c Compiler, rows []map[string]MutationAssignment, union map[string]bool, node SelectNode, conflict *Conflict) (Statement, error) {
	c.BeginStatement(q.ScopeContext)
	alias := q.Table
	if conflict != nil {
		names, err := NamesInSelects(node)
		if err != nil {
			return Statement{}, err
		}
		alias = names.Allocate("foundry_upsert")
	}
	prefix, err := c.CompileCTEs(node)
	if err != nil {
		return Statement{}, err
	}
	var columns, quotedNames []string
	for _, col := range q.Model.Columns {
		if union[col.Name] {
			columns = append(columns, col.Name)
			quotedNames = append(quotedNames, Quoted(col.Name))
		}
	}
	values := make([]string, len(rows))
	for i, row := range rows {
		parts := make([]string, len(columns))
		for j, name := range columns {
			parts[j] = "DEFAULT"
			if a, present := row[name]; present {
				parts[j], err = c.AssignmentParameter(name, a.Bind)
				if err != nil {
					return Statement{}, err
				}
			}
		}
		values[i] = "(" + strings.Join(parts, ", ") + ")"
	}
	c.Sources = map[string]map[string]Column{alias: c.Columns}
	conflictSQL := ""
	if conflict != nil {
		c.Sources[ConflictProposedTable] = c.Columns
		conflictSQL, err = conflict.Compile(&c, q.Table, alias, q.Model.Columns, q.visibilityPredicates())
		if err != nil {
			return Statement{}, err
		}
	}
	// Empty batches are still fully validated, but have no executable statement.
	if len(rows) == 0 {
		return Statement{}, nil
	}
	var sql strings.Builder
	sql.WriteString(prefix + "INSERT INTO " + QuotedTable(q.Table))
	if conflict != nil {
		sql.WriteString(" AS " + Quoted(alias))
	}
	if len(columns) == 0 {
		sql.WriteString(" DEFAULT VALUES")
	} else {
		sql.WriteString(" (" + strings.Join(quotedNames, ", ") + ") VALUES " + c.rowsFragment(values))
	}
	sql.WriteString(conflictSQL + " RETURNING " + SelectedColumns(alias, q.Model.Columns))
	return c.Statement(sql.String()), nil
}
