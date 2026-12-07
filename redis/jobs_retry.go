package redis

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/jobs"
)

var _ jobs.RetryBackend = (*JobBackend)(nil)

// JobRetry requeues an eligible failed job using the retry token and an atomically checked record fingerprint.
// An already applied token reports no change.
func (b *JobBackend) JobRetry(ctx context.Context, key jobs.Key, request jobs.RetryRequest) (bool, error) {
	if err := request.Validate(); err != nil {
		return false, err
	}
	found, err := b.JobInspect(ctx, key, request.Target.ID)
	if err != nil {
		return false, err
	}
	record, ok := found.Get()
	if !ok {
		return false, jobs.ErrNotRetryable
	}
	already, err := jobs.CheckRetry(record, request)
	if err != nil || already {
		return false, err
	}
	requestData, err := observedFailureRequest("retry", record)
	if err != nil {
		return false, err
	}
	// Read only to calculate the shared fingerprint. The script compares every
	// fingerprint input under the queue authority before changing any state.
	requestData.RetryToken, requestData.MaxRetries = request.Token, jobs.MaxManualRetries
	reply, err := b.command(ctx, key, requestData)
	if err == nil && reply.Changed {
		b.signal(key)
	}
	return reply.Changed, err
}

func observedFailureRequest(operation string, record jobs.Record) (jobRequest, error) {
	target := record.Envelope.Target()
	encoded, err := record.Envelope.MarshalJSON()
	return jobRequest{
		Op: operation, ID: target.ID.String(), Name: target.Name, Version: target.Version,
		Envelope: string(encoded), ExpectedCreated: record.CreatedAt.UnixMilli(), ExpectedFinished: record.FinishedAt.UnixMilli(),
		ExpectedAttempts: record.Attempts, ExpectedRetries: record.Retries,
	}, err
}
