package session

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/credential"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Store borrows a backend and owns limits shared by its typed session bindings.
// The caller owns the backend's database/connection lifecycle.
type Store struct {
	backend Backend
	config  Config
	gate    *credential.Gate
}

// NewStore validates and borrows backend and creates bounded session-operation
// admission.
func NewStore(backend Backend, config Config) (*Store, error) {
	if nilvalue.Is(backend) {
		return nil, safeerror.NewFault(fault.Invalid, "session store requires a backend")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Store{backend: backend, config: config, gate: credential.NewGate(config.MaxConcurrent, config.Timeout)}, nil
}
func (s *Store) validate() error {
	if s == nil || s.gate == nil {
		return safeerror.NewFault(fault.Invalid, "sessions require a bound store")
	}
	return nil
}
func (s *Store) execute(ctx context.Context, fn func(context.Context) error) error {
	if err := s.validate(); err != nil {
		return err
	}
	return s.gate.Execute(ctx, fn)
}
