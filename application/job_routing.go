package application

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

// warnUnconsumedJobQueues reports, in a process whose settings enable a worker, each
// registered job of the worker's connection whose policy queue that worker does
// not consume, and the queue of queued event listeners alike. Definition.Dispatch
// routes to that queue while Definition.On ignores it, so the difference is
// legitimate but easy to miss. It only warns: routing is unchanged. Without a
// worker nothing is known about the consumers.
func warnUnconsumedJobQueues(ctx context.Context, s Settings, declarations []JobDeclaration, logger *slog.Logger) {
	if !s.Worker.Enabled {
		return
	}
	worker := s.Worker.Connection
	if worker == "" {
		worker = s.Services.Jobs.Default
	}
	connection, configured := s.Services.Jobs.Connections[worker]
	// The sync driver runs a job in its caller, whatever its queue.
	if !configured || connection.Driver == infrastructure.SyncJobs {
		return
	}
	consumed := []jobs.Queue{connection.DefaultQueue}
	if len(s.Worker.Config.Queues) > 0 {
		consumed = consumed[:0]
		for _, subscription := range s.Worker.Config.Queues {
			consumed = append(consumed, subscription.Queue)
		}
	}
	names := make([]string, len(consumed))
	for i, queue := range consumed {
		names[i] = string(queue)
	}
	workerQueues := strings.Join(names, ",")
	if events := s.Features.Events; events.Enabled && events.QueuedListeners {
		connection, policy, err := resolveListenerDestination(events, s.Services.Jobs)
		if err == nil && connection == worker && !slices.Contains(consumed, policy.Queue) {
			logger.WarnContext(ctx, "the queue of queued event listeners is not consumed by this process's worker",
				"connection", string(connection), "listener_queue", string(policy.Queue), "worker_queues", workerQueues)
		}
	}
	for _, declaration := range declarations {
		name := declaration.connection
		if name == "" {
			name = s.Services.Jobs.Default
		}
		if declaration.internal || name != worker {
			continue
		}
		if slices.Contains(consumed, declaration.policy.Queue) {
			continue
		}
		logger.WarnContext(ctx, "job policy queue is not consumed by this process's worker; Definition.Dispatch routes there, Definition.On uses the connection default",
			"job", string(declaration.name), "version", uint64(declaration.version), "connection", string(name),
			"policy_queue", string(declaration.policy.Queue), "worker_queues", workerQueues)
	}
}
