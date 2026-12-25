package application

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
)

// warnUnconsumedJobQueues reports, in a process whose settings enable a worker,
// the queues of the worker's connection that this worker does not consume although
// something routes there: the connection's default queue when the connection has a
// job, which Definition.On sends there, or an event outbox, the policy queue of each
// registered job, which Definition.Dispatch uses, and the queue of queued event
// listeners. Another worker may consume them, so it only warns: routing is unchanged.
// Without a worker nothing is known about the consumers.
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
	onWorker := func(name jobs.ConnectionName) bool { return cmp.Or(name, s.Services.Jobs.Default) == worker }
	routed := slices.ContainsFunc(declarations, func(d JobDeclaration) bool { return onWorker(d.connection) })
	for _, name := range s.Features.Outbox.Events {
		routed = routed || onWorker(name)
	}
	if routed && !slices.Contains(consumed, connection.DefaultQueue) {
		logger.WarnContext(ctx, "the connection's default queue is not consumed by this process's worker; Definition.On and framework jobs route there",
			"connection", string(worker), "default_queue", string(connection.DefaultQueue), "worker_queues", workerQueues)
	}
	if events := s.Features.Events; events.Enabled && events.QueuedListeners {
		connection, policy, err := resolveListenerDestination(events, s.Services.Jobs)
		if err == nil && connection == worker && !slices.Contains(consumed, policy.Queue) {
			logger.WarnContext(ctx, "the queue of queued event listeners is not consumed by this process's worker",
				"connection", string(connection), "listener_queue", string(policy.Queue), "worker_queues", workerQueues)
		}
	}
	for _, declaration := range declarations {
		if declaration.internal || !onWorker(declaration.connection) || slices.Contains(consumed, declaration.policy.Queue) {
			continue
		}
		logger.WarnContext(ctx, "job policy queue is not consumed by this process's worker; Definition.Dispatch routes there, Definition.On uses the connection default",
			"job", string(declaration.name), "version", uint64(declaration.version), "connection", string(worker),
			"policy_queue", string(declaration.policy.Queue), "worker_queues", workerQueues)
	}
}
