package sqlcallback

import (
	"database/sql"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Decode publishes only complete values. The trusted capability is supplied
// only by the codec owner's private framework constructor, never by applications.
// The batch is the collection of the decoded row, or nil.
func Decode[T any](batch *RowBatch, operation string, decode func(any) (T, error), source any, trusted bool) (T, error) {
	if trusted {
		decoded, err := decode(source)
		return complete(operation, decoded, err)
	}
	var decoded T
	err := batch.isolated(operation, func() error {
		var failure error
		decoded, failure = decode(source)
		return failure
	})
	if err != nil {
		return *new(T), safeerror.Wrap(operation+" failed", err)
	}
	return decoded, nil
}

func complete[T any](operation string, decoded T, err error) (T, error) {
	if err != nil {
		return *new(T), safeerror.Wrap(operation+" failed", callback.Returned(operation, err))
	}
	return decoded, nil
}

// NewScanner retains the codec owner's capability. Its public Scan preserves
// error identity; its native SQL view seals causes until the database owner
// regains control. Both views use the same allocation and destination.
// A trusted codec around an application decoder also gives decodeIn, which
// replaces decode and receives the collection that this decoder belongs to.
// Keep the destination closure shared across codec call sites. Inlining this
// constructor replicates generic closures in every column/aggregate adapter.
//
//go:noinline
func NewScanner[T any](decode func(any) (T, error), decodeIn func(*RowBatch, any) (T, error), destination *T, trusted bool) sql.Scanner {
	s := &codecScanner{}
	s.scan = func(batch *RowBatch, source any) error {
		if destination == nil || decode == nil {
			return safeerror.NewFault(fault.Invalid, "invalid database codec value or destination")
		}
		const operation = "database value scanning"
		var decoded T
		var err error
		if trusted && decodeIn != nil {
			decoded, err = decodeIn(batch, source)
			decoded, err = complete(operation, decoded, err)
		} else {
			decoded, err = Decode(batch, operation, decode, source, trusted)
		}
		if err != nil {
			return err
		}
		*destination = decoded
		return nil
	}
	s.native.source = s
	return s
}

// This private concrete type is the scanner capability. Destination adaptation
// uses an exact assertion, so embedding cannot confer it on an overriding Scan.
// Only the destination closure is generic; SQL adapters are shared by all types.
type codecScanner struct {
	scan    func(*RowBatch, any) error
	native  nativeCodecScanner
	refused bool
}

// Refused returns the position of the destination of NewScanner that did not accept its
// value in a failed Rows.Scan.
func Refused(destinations []any) (int, bool) {
	position := slices.IndexFunc(destinations, func(destination any) bool {
		scanner, ok := destination.(*codecScanner)
		return ok && scanner.refused
	})
	return position, position >= 0
}

func (s *codecScanner) Scan(source any) error {
	if s == nil {
		return safeerror.NewFault(fault.Invalid, "invalid database codec value or destination")
	}
	return s.scan(nil, source)
}

type nativeCodecScanner struct {
	source *codecScanner
	batch  *RowBatch
}

func (s *nativeCodecScanner) Scan(source any) error {
	if s == nil {
		return safeerror.Seal("scan SQL value failed", safeerror.NewFault(fault.Invalid, "invalid database codec value or destination"))
	}
	err := s.source.scan(s.batch, source)
	if err != nil {
		s.source.refused = true
		return safeerror.Seal("scan SQL value failed", callback.Returned("scan SQL value", err))
	}
	return nil
}
