package querycore

type DistinctKind uint8

const (
	NoDistinct DistinctKind = iota
	DistinctRows
	DistinctOn
)

type DistinctSpec struct {
	// Kind selects no DISTINCT, DISTINCT or DISTINCT ON.
	Kind DistinctKind
	// Keys are the DISTINCT ON expressions, required for DistinctOn and refused otherwise. ORDER BY may use
	// another expression only after it has listed every key.
	Keys []ValueExpression
}
