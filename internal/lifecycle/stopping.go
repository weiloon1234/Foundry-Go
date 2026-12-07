package lifecycle

import "context"

// Stopping is the application context canceled when shutdown is requested.
// The typed binding is private to framework packages.
type Stopping struct{ context.Context }

const StoppingKey = "foundry.lifecycle.stopping"
