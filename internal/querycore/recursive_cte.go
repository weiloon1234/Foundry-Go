package querycore

// Pointer identity binds the working table to one recursive declaration without
// making the AST cyclic or giving an escaped self-reference a new definition.
type RecursiveReference struct {
	// Name is the CTE name that the recursive step reads the working table by.
	Name string
	// Columns are the working table's columns, taken from the anchor query.
	Columns []Column
}

type RecursiveCTE struct {
	// Reference identifies the working table; Step must read this same pointer exactly once.
	Reference *RecursiveReference
	// Step is the recursive SELECT, with one selection for each CTE column.
	Step SelectNode
	// Operator joins the anchor and Step; only UnionSet and UnionAllSet are accepted.
	Operator SetOperator
}
