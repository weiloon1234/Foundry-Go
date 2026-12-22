package querycore

type LockStrength uint8

const (
	LockUpdate LockStrength = iota + 1
	LockNoKeyUpdate
	LockShare
	LockKeyShare
)

type LockBehavior uint8

const (
	LockWait LockBehavior = iota
	LockNoWait
	LockSkip
)

type LockSpec struct {
	// Strength selects the FOR clause; zero is refused.
	Strength LockStrength
	// Behavior selects what happens on an already locked row; zero is LockWait.
	Behavior LockBehavior
	// Targets are the source names (alias, else table) that an explicit clause locks, each one once.
	Targets []string
	// Explicit writes OF Targets, which must then be non-empty. When false the lock covers every source: CTE
	// rows stay unlocked, and a nullable join side or a set-operation source is refused.
	Explicit bool
}

// LockSources tracks null extension introduced by every join, including a
// later RIGHT/FULL JOIN that makes an earlier preserved side nullable.
func LockSources(s SelectNode) ([]TableSource, []bool) {
	sources := []TableSource{s.Source}
	nullable := []bool{false}
	nullablePrefix := 0
	for _, join := range s.Joins {
		if join.Kind == RightJoin || join.Kind == FullJoin {
			nullablePrefix = len(sources)
		}
		sources = append(sources, join.Source)
		nullable = append(nullable, join.Kind == LeftJoin || join.Kind == FullJoin)
	}
	for i := 0; i < nullablePrefix; i++ {
		nullable[i] = true
	}
	return sources, nullable
}
