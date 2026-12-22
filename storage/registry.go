package storage

import (
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MaxDisks is the most disks one Registry holds; NewRegistry refuses more with LimitExceeded.
const MaxDisks = namedservice.MaxEntries

// Declaration is a reusable typed disk descriptor. IDs are explicit, not guessed
// from default configuration. Separate domain concerns should declare disks once.
type Declaration struct{ id DiskID }

// DefineDisk creates an unvalidated reusable declaration for id.
func DefineDisk(id DiskID) Declaration { return Declaration{id: id} }

// ID returns the declared disk identifier.
func (d Declaration) ID() DiskID { return d.id }

// Validate checks the declared disk identifier.
func (d Declaration) Validate() error { return d.id.Validate() }

// Bind constructs a disk for the declared identifier while borrowing backend.
func (d Declaration) Bind(backend Backend, config Config) (*Disk, error) {
	return NewDisk(d.id, backend, config)
}

// Resolve validates the declaration and retrieves its disk from registry.
func (d Declaration) Resolve(registry *Registry) (*Disk, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return registry.Disk(d.id)
}

// Registry is immutable and borrows its disks. The lifecycle owner closes each
// disk before its backend. Registry construction and resolution perform no I/O.
type Registry struct {
	disks    map[DiskID]*Disk
	names    []DiskID
	selected DiskID
}

// NewRegistry borrows valid disks, rejecting duplicate identifiers and excessive entries.
func NewRegistry(disks ...*Disk) (*Registry, error) {
	if len(disks) > MaxDisks {
		return nil, newFailure(LimitExceeded, OpenOperation, NotApplicable, nil)
	}
	registry := &Registry{disks: make(map[DiskID]*Disk, len(disks))}
	for _, disk := range disks {
		if err := disk.Validate(); err != nil {
			return nil, err
		}
		if _, duplicate := registry.disks[disk.ID()]; duplicate {
			return nil, safeerror.NewFault(fault.Duplicate, "storage disk is already registered")
		}
		registry.disks[disk.ID()] = disk
		registry.names = append(registry.names, disk.ID())
	}
	slices.Sort(registry.names)
	return registry, nil
}

// Disk resolves an explicit identifier, returning a missing fault for an unregistered
// disk.
func (r *Registry) Disk(id DiskID) (*Disk, error) {
	if r == nil || r.disks == nil {
		return nil, newFailure(Invalid, OpenOperation, NotApplicable, nil)
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	disk, exists := r.disks[id]
	if !exists {
		return nil, safeerror.NewFault(fault.Missing, "storage disk is not registered")
	}
	return disk, nil
}

// Disks returns an owned, sorted list of registered identifiers.
func (r *Registry) Disks() []DiskID {
	if r == nil {
		return nil
	}
	return slices.Clone(r.names)
}

// NewDefaultRegistry selects an existing disk. Default is an alias, never a
// separately opened backend. NewRegistry remains available for explicit-only use.
func NewDefaultRegistry(selected DiskID, disks ...*Disk) (*Registry, error) {
	r, err := NewRegistry(disks...)
	if err != nil {
		return nil, err
	}
	if _, err = r.Disk(selected); err != nil {
		return nil, err
	}
	r.selected = selected
	return r, nil
}

// Default returns the selected existing disk or a missing fault when no default is
// configured.
func (r *Registry) Default() (*Disk, error) {
	if r == nil || r.selected == "" {
		return nil, safeerror.NewFault(fault.Missing, "default storage disk is not configured")
	}
	return r.Disk(r.selected)
}

// DefaultName returns the selected identifier, or an empty identifier when absent.
func (r *Registry) DefaultName() DiskID {
	if r == nil {
		return ""
	}
	return r.selected
}
