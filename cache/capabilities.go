package cache

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Requirements declares capabilities an application's cache declarations need.
// Assembly checks them before boot instead of failing at the first request.
type Requirements struct {
	// Tags requires tag support, for WithTags views and InvalidateTags. The file and PostgreSQL adapters
	// do not have it.
	Tags bool
	// Counters requires atomic increments for counter families, tagged ones included on an adapter with
	// tags.
	Counters bool
	// Entries requires Exists and Expire, their tagged forms included on an adapter with tags.
	Entries bool
	// Batches requires atomic batch removal with ForgetMany. GetMany and PutMany work without it.
	Batches bool
	// DistributedFills requires fills coordinated across instances by a lease, as NewCoordinatedStore
	// provides. Configured assembly builds such a store when this is set, and only for the Redis driver.
	DistributedFills bool
}

// Require returns fault.Invalid if the store lacks any requested capability.
func (s *Store) Require(required Requirements) error {
	if s == nil || s.backend == nil {
		return safeerror.NewFault(fault.Invalid, "cache store is not initialized")
	}
	_, tags := s.backend.(TaggedBackend)
	_, counters := s.backend.(CounterBackend)
	_, entries := s.backend.(EntryBackend)
	_, batches := s.backend.(BatchBackend)
	if required.Tags && !tags || required.Counters && !counters || required.Entries && !entries || required.Batches && !batches || required.DistributedFills && s.coordination == nil {
		return safeerror.NewFault(fault.Invalid, "cache backend does not support required capabilities")
	}
	if tags {
		_, counter := s.backend.(TaggedCounterBackend)
		_, entry := s.backend.(TaggedEntryBackend)
		_, batch := s.backend.(TaggedBatchBackend)
		if required.Counters && !counter || required.Entries && !entry || required.Batches && !batch {
			return safeerror.NewFault(fault.Invalid, "cache backend does not support required namespace capabilities")
		}
	}
	return nil
}
