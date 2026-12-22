package storage

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxBatchDelete bounds one DeleteMany operation.
const MaxBatchDelete = 1000

// BatchDeleter deletes several keys unconditionally in one adapter call, which
// need not be one provider request. Results align with keys; nil means deleted
// or already absent. Disk applies a call-level error to every key and ignores
// any per-key results returned with it.
type BatchDeleter interface {
	// DeleteBatch unconditionally deletes keys and returns aligned per-key results or a
	// call-level failure.
	DeleteBatch(ctx context.Context, keys []ObjectKey) ([]error, error)
}

// DeleteFailure is one key a batch did not delete; Err is a classified
// *Error whose Outcome distinguishes unchanged from uncertain deletion.
type DeleteFailure struct {
	Key ObjectKey
	Err error
}

// DeleteManyResult separates successfully deleted keys from classified per-key failures.
type DeleteManyResult struct {
	Deleted []ObjectKey
	Failed  []DeleteFailure
}

// DeleteMany unconditionally deletes up to MaxBatchDelete distinct keys under
// one operation slot, using BatchDeleter when the adapter provides it. It is
// idempotent for absent keys and never implies a transaction: inspect Failed.
// When any key fails, it returns the result with an Unavailable error; each
// DeleteFailure.Err carries that key's outcome, and a call-level error reports
// keys whose outcome is unknown as Failed. The returned error's Outcome covers
// the whole batch: Unchanged when it is certain that no key was deleted, Applied
// when it is certain that every key was, and Unknown otherwise.
func (d *Disk) DeleteMany(ctx context.Context, keys []ObjectKey) (DeleteManyResult, error) {
	if err := d.Validate(); err != nil {
		return DeleteManyResult{}, err
	}
	if len(keys) == 0 || len(keys) > MaxBatchDelete {
		return DeleteManyResult{}, newFailure(Invalid, DeleteOperation, Unchanged, nil)
	}
	owned := make([]ObjectKey, len(keys))
	seen := make(map[ObjectKey]bool, len(keys))
	for i, key := range keys {
		if err := key.Validate(); err != nil {
			return DeleteManyResult{}, err
		}
		if seen[key] {
			return DeleteManyResult{}, newFailure(Invalid, DeleteOperation, Unchanged, nil)
		}
		seen[key], owned[i] = true, key
	}
	op, release, err := d.begin(ctx, DeleteOperation)
	if err != nil {
		return DeleteManyResult{}, err
	}
	defer release()
	results := make([]error, len(owned))
	if batch, ok := d.backend.(BatchDeleter); ok {
		var returned []error
		err = callback.Isolated("storage batch delete", func() error { var err error; returned, err = batch.DeleteBatch(op, owned); return err })
		if err == nil && len(returned) != len(owned) {
			err = newFailure(IntegrityFailed, DeleteOperation, Unknown, nil)
		}
		if err != nil {
			err = finish(DeleteOperation, op, err, Applied)
			for i := range results {
				results[i] = err
			}
		} else {
			copy(results, returned)
		}
	} else {
		for i, key := range owned {
			if op.Err() != nil {
				results[i] = finish(DeleteOperation, op, nil, Unchanged)
				continue
			}
			results[i] = callback.Isolated("storage delete", func() error { return d.backend.Delete(op, key, DeleteOptions{}) })
		}
	}
	var result DeleteManyResult
	var failures error
	for i, key := range owned {
		failed := results[i]
		if failed != nil {
			failed = finish(DeleteOperation, op, failed, Applied)
		}
		if failed == nil {
			result.Deleted = append(result.Deleted, key)
			continue
		}
		result.Failed = append(result.Failed, DeleteFailure{Key: key, Err: failed})
		failures = safeerror.Join("operation failed", failures, failed)
	}
	if failures != nil {
		return result, newFailure(Unavailable, DeleteOperation, batchOutcome(result), failures)
	}
	return result, nil
}

// batchOutcome describes a batch with at least one failed key. A deleted key
// counts as Applied, and keys that disagree make the batch Unknown.
func batchOutcome(result DeleteManyResult) Outcome {
	outcome := mutationOutcome(result.Failed[0].Err)
	if len(result.Deleted) > 0 && outcome != Applied {
		return Unknown
	}
	for _, failed := range result.Failed[1:] {
		if mutationOutcome(failed.Err) != outcome {
			return Unknown
		}
	}
	return outcome
}
