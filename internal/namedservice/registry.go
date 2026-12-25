// Package namedservice owns immutable named/default selection for service families.
package namedservice

import (
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const MaxEntries = 128

type Name interface {
	~string
	Validate() error
}

func Validate(name string) error {
	if !identifier.Semantic(name) {
		return safeerror.NewFault(fault.Invalid, "invalid service name")
	}
	return nil
}

// Unknown reports that a setting selects a name that its collection does not
// have, also when the setting is empty and its default name is meant. It prints
// the name only when it has the form of a service name.
func Unknown[N ~string](setting string, selected N, collection string) error {
	if !identifier.Semantic(string(selected)) {
		return safeerror.NewFault(fault.Missing, setting+" does not select an entry of "+collection)
	}
	return safeerror.NewFault(fault.Missing, setting+" selects \""+string(selected)+"\", which is not in "+collection)
}

type Entry[N Name, V any] struct {
	Name  N
	Value *V
}
type Registry[N Name, V any] struct {
	values   map[N]*V
	names    []N
	selected N
}

func New[N Name, V any](selected N, entries []Entry[N, V]) (*Registry[N, V], error) {
	if err := selected.Validate(); err != nil {
		return nil, err
	}
	if len(entries) == 0 || len(entries) > MaxEntries {
		return nil, safeerror.NewFault(fault.Invalid, "named services require a bounded nonempty collection")
	}
	r := &Registry[N, V]{values: make(map[N]*V, len(entries)), selected: selected}
	for _, entry := range entries {
		if err := entry.Name.Validate(); err != nil {
			return nil, err
		}
		if entry.Value == nil {
			return nil, safeerror.NewFault(fault.Invalid, "named service is nil")
		}
		if _, ok := r.values[entry.Name]; ok {
			return nil, safeerror.NewFault(fault.Duplicate, "service name is duplicated")
		}
		r.values[entry.Name] = entry.Value
		r.names = append(r.names, entry.Name)
	}
	if _, ok := r.values[selected]; !ok {
		return nil, safeerror.NewFault(fault.Missing, "default service is not registered")
	}
	slices.Sort(r.names)
	return r, nil
}
func (r *Registry[N, V]) Get(name N) (*V, error) {
	if r == nil {
		return nil, safeerror.NewFault(fault.Invalid, "named services are not initialized")
	}
	if err := name.Validate(); err != nil {
		return nil, err
	}
	value, ok := r.values[name]
	if !ok {
		return nil, safeerror.NewFault(fault.Missing, "named service is not registered")
	}
	return value, nil
}
func (r *Registry[N, V]) Default() (*V, error) {
	if r == nil {
		return nil, safeerror.NewFault(fault.Invalid, "named services are not initialized")
	}
	return r.Get(r.selected)
}
func (r *Registry[N, V]) Names() []N {
	if r == nil {
		return nil
	}
	return slices.Clone(r.names)
}
func (r *Registry[N, V]) DefaultName() N {
	if r == nil {
		var zero N
		return zero
	}
	return r.selected
}
