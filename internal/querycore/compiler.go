package querycore

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Statement is a compiled parameterized PostgreSQL statement. SQLText and
// Bindings are explicit inspection/integration boundaries. It has no redacting
// formatter: a value that applications can format keeps it in a *StatementState,
// behind its own redacting Format, as orm.Statement does.
type Statement struct {
	// SQLText is the PostgreSQL text, with $1-style placeholders for Bindings.
	SQLText string
	// Bindings holds the parameter values in placeholder order: Bindings[0] is $1. They are not redacted.
	Bindings []any
	// Shape is the statement text with bound values written as ? and repeated lists and rows collapsed, used to
	// group repeated statements. It is empty without active statement diagnostics, and for raw SQL.
	Shape string
}

type ReadKind uint8

const (
	ReadModels ReadKind = iota
	ReadCount
	ReadExists
)

type Compiler struct {
	fragments *statementFragments
	opaque    bool
	// AllowLocks permits row locks and sources that require a transaction; without it both are refused.
	AllowLocks bool
	// LockWork counts the row lock validation work of the statement; compilation fails above MaxExpressionNodes.
	LockWork int
	// Ctes holds the statement's WITH definitions by name; a CTE source must point to the one registered here.
	Ctes map[string]*CteNode
	// Self is the working-table reference of the recursive CTE being compiled, nil outside one.
	Self *RecursiveReference
	// DirectSelf marks a SELECT that reads the recursive working table in FROM or a join; it refuses aggregates.
	DirectSelf bool
	// InWindow marks a position that refuses window functions, such as inside another window or in HAVING checks.
	InWindow bool
	// IndexTarget selects the ON CONFLICT index target form: values are inlined as literals, columns are
	// unqualified and raw SQL is refused.
	IndexTarget bool
	// Outer is the enclosing visibility a correlated subquery may read, nil when the SELECT is not correlated.
	Outer *OuterScope
	// Keys holds the GROUP BY and DISTINCT ON keys of the SELECT being compiled, nil until one is registered.
	Keys *SelectKeys
	// FieldObserver, when not nil, receives each column reference the compiler checks, with the SELECT depth of
	// that check. A correlated reference is reported again with the enclosing depth.
	FieldObserver func(int, FieldRef)
	// Arguments collects the bound values in placeholder order: $n refers to Arguments[n-1].
	Arguments []any
	// Columns holds the target model's columns by name; references are checked against it when Sources is nil.
	Columns map[string]Column
	// Sources holds, by alias or table name, the columns of each source of the SELECT being compiled.
	Sources map[string]map[string]Column
	// ScopeContext is the executing call's context; it resolves context
	// global scopes, including those lowered from related queries.
	ScopeContext context.Context
	// ScopeShapeOnly compiles a global scope that has no context as TRUE, for checks that discard the SQL.
	ScopeShapeOnly bool
	// SelectDepth is the nesting depth of the SELECT being compiled, limited to MaxExpressionDepth.
	SelectDepth int
	// SelectNodes counts the SELECTs compiled for the statement, limited to MaxExpressionNodes.
	SelectNodes int
	// ExpressionNodes counts the expression nodes validated for the statement, limited to MaxExpressionNodes.
	ExpressionNodes int
	// ValueDepth is the nesting depth of the value expression being validated, limited to MaxExpressionDepth.
	ValueDepth int
	// ScalarSQLBytes counts expanded scalar, literal and raw SQL text, limited to MaxScalarSQLBytes.
	ScalarSQLBytes int
}

func NewCompiler(columns []Column) Compiler {
	c := Compiler{Columns: make(map[string]Column, len(columns))}
	for _, column := range columns {
		c.Columns[column.Name] = column
	}
	return c
}

func SelectedColumns(table string, columns []Column) string {
	names := make([]string, len(columns))
	for i, column := range columns {
		names[i] = Qualified(FieldRef{table, column.Name})
	}
	return strings.Join(names, ", ")
}

// CountNode drops plain column orders outside DISTINCT ON and limit/offset
// windows. Computed orders can affect grouping, including opaque SQL.
func CountNode(node SelectNode) SelectNode {
	if _, limited := node.Limit.Get(); !limited && node.Offset == 0 && node.Distinct.Kind != DistinctOn {
		var orders []OrderNode
		for _, order := range node.Orders {
			if _, plain := UnwrapSensitivity(order.Expression).(FieldRef); !plain {
				orders = append(orders, order)
			}
		}
		node.Orders = orders
	}
	return node
}

func Quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func QuotedTable(table string) string {
	return strings.ReplaceAll(Quoted(table), ".", `"."`)
}

func Qualified(field FieldRef) string { return QuotedTable(field.Table) + "." + Quoted(field.Column) }

func (c *Compiler) Parameter(value any) (string, error) {
	if c.IndexTarget {
		return c.SchemaLiteral(value)
	}
	if len(c.Arguments) >= MaxParameters {
		return "", safeerror.NewFault(fault.Invalid, "query exceeds PostgreSQL parameter bound")
	}
	if data, ok := value.([]byte); ok {
		value = slices.Clone(data)
	}
	c.Arguments = append(c.Arguments, value)
	return c.fragment("$"+strconv.Itoa(len(c.Arguments)), "?"), nil
}

func (c *Compiler) Expression(e Expression) (string, error) { return c.ExpressionAt(e, nil, false) }

func (c *Compiler) ExpressionAt(e Expression, grouped map[FieldRef]bool, grouping bool) (string, error) {
	switch e := e.(type) {
	case RawFragment:
		return c.RawSQL(e)
	case Comparison:
		return c.Comparison(e, grouped, grouping)
	case SubqueryPredicate:
		return c.SubqueryPredicate(e, grouped, grouping)
	case BinaryComparison:
		if (e.Operator == Like || e.Operator == InsensitiveLike) && !e.Text {
			return "", safeerror.NewFault(fault.Invalid, "text pattern operations require a text capability")
		}
		op, ok := BinaryOperator(e.Operator)
		if !ok {
			return "", safeerror.NewFault(fault.Invalid, "invalid value comparison operator")
		}
		left, err := c.SelectedExpression(e.Left, grouped, grouping)
		if err != nil {
			return "", err
		}
		right, err := c.SelectedExpression(e.Right, grouped, grouping)
		if err != nil {
			return "", err
		}
		return "(" + left + " " + op + " " + right + ")", nil
	case RowComparison:
		return c.RowComparison(e, grouped, grouping)
	case ScopeNode:
		if c.ScopeShapeOnly && c.ScopeContext == nil && e.Context == nil {
			return "TRUE", nil
		}
		resolved, err := e.Resolved(c.ScopeContext)
		if err != nil {
			return "", err
		}
		return c.ExpressionAt(resolved, grouped, grouping)
	case Junction:
		if len(e.Children) == 0 {
			// Neutral dynamic filters: an empty AND is TRUE, an empty OR FALSE.
			if e.Any {
				return "FALSE", nil
			}
			return "TRUE", nil
		}
		parts := make([]string, len(e.Children))
		for i, child := range e.Children {
			text, err := c.ExpressionAt(child, grouped, grouping)
			if err != nil {
				return "", err
			}
			parts[i] = text
		}
		join := " AND "
		if e.Any {
			join = " OR "
		}
		return "(" + strings.Join(parts, join) + ")", nil
	case Negation:
		text, err := c.ExpressionAt(e.Child, grouped, grouping)
		return "(NOT " + text + ")", err
	default:
		return "", safeerror.NewFault(fault.Invalid, "invalid query expression")
	}
}

func (c *Compiler) Where(sql *strings.Builder, predicates []Expression) error {
	return c.ConditionClause(sql, "WHERE", predicates)
}

func (c *Compiler) ConditionClause(sql *strings.Builder, clause string, predicates []Expression) error {
	return c.ConditionClauseAt(sql, clause, predicates, nil, false)
}

func (c *Compiler) ConditionClauseAt(sql *strings.Builder, clause string, predicates []Expression, grouped map[FieldRef]bool, grouping bool) error {
	for i, predicate := range predicates {
		text, err := c.ExpressionAt(predicate, grouped, grouping)
		if err != nil {
			return err
		}
		if i == 0 {
			sql.WriteString(" " + clause + " ")
		} else {
			sql.WriteString(" AND ")
		}
		sql.WriteString(text)
	}
	return nil
}

func (c *Compiler) Comparison(e Comparison, grouped map[FieldRef]bool, grouping bool) (string, error) {
	if e.Operator == TrigramMatch && (!e.Text || e.Kind != codec.TypeText) {
		return "", safeerror.NewFault(fault.Invalid, "trigram match requires a text representation")
	}
	if (e.Operator == Like || e.Operator == InsensitiveLike || EscapedPattern(e.Operator)) && !e.Text {
		return "", safeerror.NewFault(fault.Invalid, "text pattern operations require a text capability")
	}
	argumentStart := len(c.Arguments)
	field, err := c.SelectedExpression(e.Operand, grouped, grouping)
	if err != nil {
		return "", err
	}
	switch e.Operator {
	case IsNull:
		return "(" + field + " IS NULL)", nil
	case IsNotNull:
		return "(" + field + " IS NOT NULL)", nil
	case In, NotIn:
		if len(ComparisonValues(e.Values)) == 0 {
			// Validate the complete operand, but the constant emits none of its
			// SQL. Retaining its parameters would leave holes or unused bindings.
			c.DiscardArguments(argumentStart)
			if e.Operator == NotIn {
				return "TRUE", nil
			}
			return "FALSE", nil
		}
		if len(ComparisonValues(e.Values)) > MaxMembershipValues {
			return "", safeerror.NewFault(fault.Invalid, "membership list exceeds its value bound")
		}
	}
	bound, err := e.bindValues()
	if err != nil {
		return "", err
	}
	if _, column := UnwrapSensitivity(e.Operand).(FieldRef); column && !c.IndexTarget && (e.Operator == In || e.Operator == NotIn) {
		// One array parameter keeps statement text independent of list length,
		// so the driver's statement cache is reused and lists are not limited
		// by the protocol's parameter count. PostgreSQL infers the array element
		// type from the column, preserving enum, domain and citext semantics.
		// Other operands and schema literals keep one element per value.
		if literal, ok := ArrayLiteral(e.Kind, bound); ok {
			parameter, err := c.Parameter(literal)
			if err != nil {
				return "", err
			}
			if e.Operator == NotIn {
				return "(" + field + " <> ALL(" + parameter + "))", nil
			}
			return "(" + field + " = ANY(" + parameter + "))", nil
		}
	}
	parameters := make([]string, len(bound))
	for i, v := range bound {
		var err error
		parameters[i], err = c.Parameter(v)
		if err != nil {
			return "", err
		}
	}
	switch e.Operator {
	case In:
		return "(" + field + " IN (" + c.fragment(strings.Join(parameters, ", "), parameters[0]) + "))", nil
	case NotIn:
		return "(" + field + " NOT IN (" + c.fragment(strings.Join(parameters, ", "), parameters[0]) + "))", nil
	}
	op, ok := ComparisonOperator(e.Operator)
	if !ok || len(parameters) != 1 {
		return "", safeerror.NewFault(fault.Invalid, "unsupported query comparison")
	}
	result := "(" + field + " " + op + " " + parameters[0]
	if EscapedPattern(e.Operator) {
		result += " ESCAPE '!'"
	}
	return result + ")", nil
}

// LikeEscaper escapes literal text for LIKE/ILIKE with '!' as the escape.
// Fixed SQL escaping grammar, safe for concurrent use across applications.
var LikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func LikePattern(op Operator, text string) string {
	escaped := LikeEscaper.Replace(text)
	switch op {
	case StartsWith, InsensitiveStartsWith:
		return escaped + "%"
	case EndsWith, InsensitiveEndsWith:
		return "%" + escaped
	default:
		return "%" + escaped + "%"
	}
}

// RowComparison compiles (a, b) > ($1, $2) for keyset traversal.
func (c *Compiler) RowComparison(e RowComparison, grouped map[FieldRef]bool, grouping bool) (string, error) {
	op, ok := ComparisonOperator(e.Operator)
	if !ok || len(e.Operands) != len(RowValues(e.Values)) || len(e.Operands) == 0 {
		return "", safeerror.NewFault(fault.Invalid, "invalid row comparison")
	}
	left := make([]string, len(e.Operands))
	right := make([]string, len(RowValues(e.Values)))
	for i, operand := range e.Operands {
		text, err := c.SelectedExpression(operand, grouped, grouping)
		if err != nil {
			return "", err
		}
		left[i] = text
	}
	for i, v := range RowValues(e.Values) {
		parameter, err := c.Parameter(v)
		if err != nil {
			return "", err
		}
		right[i] = parameter
	}
	return "((" + strings.Join(left, ", ") + ") " + op + " (" + strings.Join(right, ", ") + "))", nil
}

func ComparisonOperator(op Operator) (string, bool) {
	switch op {
	case TrigramMatch:
		return "OPERATOR(public.%)", true
	case Equal:
		return "=", true
	case NotEqual:
		return "<>", true
	case Less:
		return "<", true
	case LessOrEqual:
		return "<=", true
	case Greater:
		return ">", true
	case GreaterOrEqual:
		return ">=", true
	case Like, Contains, StartsWith, EndsWith:
		return "LIKE", true
	case InsensitiveContains, InsensitiveLike, InsensitiveStartsWith, InsensitiveEndsWith:
		return "ILIKE", true
	case IsDistinctFrom:
		return "IS DISTINCT FROM", true
	case IsNotDistinctFrom:
		return "IS NOT DISTINCT FROM", true
	default:
		return "", false
	}
}
