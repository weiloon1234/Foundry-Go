package jobs

import (
	"context"
	"sync"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// InlineBackend is optional. An inline authority (the sync driver, jobs/inline)
// makes its dispatcher run accepted jobs synchronously in the caller instead of
// waiting for a worker kernel.
type InlineBackend interface {
	// JobInline reports whether accepted jobs execute synchronously through their dispatcher.
	JobInline() bool
}

// MaxInlineJobs bounds the jobs one inline run executes, including jobs that
// handlers dispatch while it runs.
const MaxInlineJobs = 1000

type inlineRunKey struct{}

// inlineRun collects the queues touched while one caller runs inline jobs, so
// a handler's own dispatches run after it returns instead of recursing.
type inlineRun struct {
	dispatcher *Dispatcher
	mu         sync.Mutex
	keys       []Key
	closed     bool
}

func (r *inlineRun) add(key Key) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	for _, existing := range r.keys {
		if existing == key {
			return true
		}
	}
	r.keys = append(r.keys, key)
	return true
}
func (r *inlineRun) first() (Key, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.keys) == 0 {
		r.closed = true
		return Key{}, false
	}
	return r.keys[0], true
}
func (r *inlineRun) drop(key Key) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, existing := range r.keys {
		if existing == key {
			r.keys = append(r.keys[:i], r.keys[i+1:]...)
			return
		}
	}
}

func (d *Dispatcher) inline() bool {
	backend, ok := d.backend.(InlineBackend)
	return ok && backend.JobInline()
}

// runInline executes accepted work after the dispatch admission slot is freed.
// A dispatch from a handler of the same inline run only records its queue.
// Handler outcomes are recorded on the jobs, never returned to the dispatcher.
func (d *Dispatcher) runInline(ctx context.Context, key Key) {
	if !d.inline() {
		return
	}
	if run, ok := ctx.Value(inlineRunKey{}).(*inlineRun); ok && run.dispatcher == d && run.add(key) {
		return
	}
	_, _ = d.drainInline(ctx, []Key{key})
}

// RunPending executes jobs of queue that are available now, synchronously in
// the caller, when the backend is an inline authority (the sync driver). Jobs
// released with a delay (admission, rate limits, retries) run in a later call
// once due. It returns the number of reservations processed, including ones
// released or failed without running the handler.
func (d *Dispatcher) RunPending(ctx context.Context, queue Queue) (int, error) {
	if d == nil || ctx == nil {
		return 0, safeerror.NewFault(fault.Invalid, "inline execution requires a dispatcher and context")
	}
	if !d.inline() {
		return 0, safeerror.NewFault(fault.Invalid, "job backend does not execute inline")
	}
	key, err := NewKey(d.config.Namespace, queue)
	if err != nil {
		return 0, err
	}
	return d.drainInline(ctx, []Key{key})
}

func (d *Dispatcher) inlineWorker() (*Worker, error) {
	d.inlineOnce.Do(func() {
		config := DefaultWorkerConfig(d.config.Namespace, "inline")
		config.Concurrency, config.FailureLog = 1, false
		d.inlineWorkerValue, d.inlineErr = NewWorker(d.backend, d.registry, config)
	})
	return d.inlineWorkerValue, d.inlineErr
}

// drainInline reserves and processes available jobs one at a time, the same
// way a worker would (admission, middleware, retries, overlap and history), but
// in the caller's goroutine. The caller's cancellation cancels running handlers.
func (d *Dispatcher) drainInline(ctx context.Context, keys []Key) (int, error) {
	worker, err := d.inlineWorker()
	if err != nil {
		return 0, err
	}
	run := &inlineRun{dispatcher: d, keys: keys}
	defer func() {
		run.mu.Lock()
		run.closed = true
		run.keys = nil
		run.mu.Unlock()
	}()
	work, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	work = maintenance.WithContext(observability.WithContext(work, observability.FromContext(ctx)), admissionGate(ctx))
	work = context.WithValue(work, inlineRunKey{}, run)
	state := workerRun{work: work, reserve: work}
	processed := 0
	for processed < MaxInlineJobs {
		key, ok := run.first()
		if !ok || work.Err() != nil {
			return processed, work.Err()
		}
		reservation, reservedAt, found, err := worker.reserveOne(state, key)
		if err != nil {
			return processed, err
		}
		if !found {
			run.drop(key)
			continue
		}
		worker.active.Add(1)
		worker.process(state, key, reservation, reservedAt)
		worker.active.Add(-1)
		processed++
	}
	return processed, nil
}
