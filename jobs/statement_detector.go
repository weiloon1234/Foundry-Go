package jobs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/statementlog"
)

// WithStatementDetector opens one repeated-statement scope per job attempt and
// reports its violations to the worker logger after the attempt is finalized.
// Install the same detector on the database pools. A worker with a detector
// requires WithWorkerLogger.
// Example: jobs.NewWorker(backend, registry, config, jobs.WithStatementDetector(detector), jobs.WithWorkerLogger(logger)).
func WithStatementDetector(detector *database.StatementDetector) WorkerOption {
	return func(worker *Worker) error {
		if detector == nil {
			return safeerror.NewFault(fault.Invalid, "job statement detector is required")
		}
		if worker.statements != nil {
			return safeerror.NewFault(fault.Duplicate, "job statement detector is already configured")
		}
		worker.statements = detector
		return nil
	}
}

type statementDetectorContribution struct{ detector *database.StatementDetector }

func statementDetectors(key foundation.Key[*Dispatcher]) foundation.Collection[statementDetectorContribution] {
	return foundation.NewCollection[statementDetectorContribution](fmt.Sprintf("jobs.statement-detectors.%q", key.Name()))
}

// RegisterStatementDetector contributes one detector to every worker kernel and
// inline execution of the dispatcher named by key, which then logs through the
// application logger. A dispatcher accepts one detector.
// Example: jobs.RegisterStatementDetector(registrar, key, detector).
func RegisterStatementDetector(r *foundation.Registrar, key foundation.Key[*Dispatcher], detector *database.StatementDetector) error {
	if r == nil || key.Name() == "" || detector == nil {
		return safeerror.NewFault(fault.Invalid, "job statement detector requires a dispatcher and detector")
	}
	return foundation.Contribute(r, statementDetectors(key), "statement-detector", func(foundation.Resolver) (statementDetectorContribution, error) {
		return statementDetectorContribution{detector}, nil
	})
}

func statementOptions(resolver foundation.Resolver, key foundation.Key[*Dispatcher]) ([]WorkerOption, error) {
	contributions, err := foundation.Contributions(resolver, statementDetectors(key))
	if err != nil {
		return nil, err
	}
	options := make([]WorkerOption, 0, len(contributions))
	for _, contribution := range contributions {
		options = append(options, WithStatementDetector(contribution.detector))
	}
	return options, nil
}

// reportStatements logs one attempt's scope with the identity of its job.
func (w *Worker) reportStatements(ctx context.Context, scope *database.StatementScope, envelope Envelope, attempt uint32) {
	logger := w.logger.Load()
	if logger == nil {
		return
	}
	statementlog.Report(ctx, logger, scope, slog.String("job", string(envelope.Name())),
		slog.String("job_id", envelope.ID().String()), slog.String("queue", string(envelope.Queue())),
		slog.Uint64("attempt", uint64(attempt)))
}
