package querycore

type CteMaterialization uint8

const (
	CteDefault CteMaterialization = iota
	CteMaterialized
	CteNotMaterialized
)

type CteNode struct {
	// Name is the WITH name, a SQL identifier; it must not equal a physical table the statement reads.
	Name string
	// Query is the SELECT of the definition; for a recursive CTE it is the anchor.
	Query SelectNode
	// Columns names the output columns, one for each selection of Query; an empty list is refused.
	Columns []Column
	// Materialization chooses the MATERIALIZED hint; CteDefault leaves the choice to PostgreSQL.
	// A recursive CTE refuses CteNotMaterialized.
	Materialization CteMaterialization
	// Recursion holds the recursive step, joined by UNION or UNION ALL; nil for an ordinary CTE.
	Recursion *RecursiveCTE
}
