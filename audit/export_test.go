package audit

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/database"
)

// PruneWithStep runs the scope's real batch loop with a test-supplied batch step.
// It exists only in test builds, so production behavior is unchanged.
func (s *Scope) PruneWithStep(ctx context.Context, batch int, step func(*database.Tx, *Recorder) (int64, error)) (int64, error) {
	return s.prune(ctx, batch, step)
}
