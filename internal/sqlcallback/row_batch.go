package sqlcallback

import (
	"context"
	"sync/atomic"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// RowBatch lends Next containment to a complete collection. The database owner
// must hold its stream mutex throughout Run, including callback exit and cleanup.
// Close never borrows it, nor does ScanColumn of a driver that is not Contained:
// foreign frames need their own Goexit containment to release locks before
// returning to the collection owner. For the same reason an application decoder
// runs in the batch's lane instead of on the collection's goroutine, which holds
// those locks while it scans a column.
type RowBatch struct {
	active    atomic.Bool
	operation string
	// lends reports a driver that calls a destination only during ScanColumn and
	// never two at once. Another driver may call them from anywhere.
	lends bool
	lane  callback.Lane
}

type rowBatchKey struct{}

// WithRowBatch delivers a private lease to the connector wrapper. It is removed
// before calling an application driver, so nested/retained driver contexts cannot
// borrow another stream's containment.
func WithRowBatch(ctx context.Context) (context.Context, *RowBatch) {
	batch := new(RowBatch)
	return context.WithValue(ctx, rowBatchKey{}, batch), batch
}

func rowBatch(ctx context.Context) *RowBatch {
	batch, _ := ctx.Value(rowBatchKey{}).(*RowBatch)
	return batch
}

func driverContext(ctx context.Context) context.Context {
	if rowBatch(ctx) != nil {
		return context.WithValue(ctx, rowBatchKey{}, nil)
	}
	return ctx
}

// Run contains the whole sequential iteration. A driver Goexit retains the
// same diagnostic as an individually isolated Next, and is identified separately
// so the stream owner can classify its outcome before closing rows.
func (b *RowBatch) Run(operation string, fn func() error) (err error, driverExit bool) {
	returned := false
	err = callback.Isolated(operation, func() error {
		defer b.lane.Close()
		b.active.Store(true)
		defer b.active.Store(false)
		failure := fn()
		returned = true
		return failure
	})
	if !returned && b.operation != "" {
		return safeerror.Seal(b.operation+" failed", safeerror.NewFault(fault.Panicked, b.operation+" exited without returning")), true
	}
	return err, false
}

// isolated runs an application decoder of the scanned row. Outside a running
// collection, and for a nil batch, it has a goroutine of its own.
func (b *RowBatch) isolated(operation string, fn func() error) error {
	if b != nil && b.lends && b.active.Load() {
		return b.lane.Isolated(operation, fn)
	}
	return callback.Isolated(operation, fn)
}

func (b *RowBatch) call(operation string, fn func() error) error {
	b.operation = operation
	err := callOwned(operation, fn)
	b.operation = ""
	return err
}
