package querycore

type ScopeRequirement struct {
	// Sources lists, by source name, the enclosing columns the subquery needs; each must be visible where it is used.
	Sources map[string][]Column
	// Err is a failure found while the correlation was declared; compiling the subquery returns it.
	Err error
}
