package infrastructure

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	lockoutmemory "github.com/weiloon1234/Foundry-Go/auth/lockout/memory"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	ratememory "github.com/weiloon1234/Foundry-Go/ratelimit/memory"
)

const (
	// RateLimitProvider identifies the provider of the configured rate-limit store.
	RateLimitProvider foundation.ProviderID = "foundry.infrastructure.ratelimits"
	// LockoutProvider identifies the provider of the configured login-lockout store.
	LockoutProvider foundation.ProviderID = "foundry.infrastructure.lockouts"
)

var (
	// RateLimitKey resolves the configured rate-limit store; it is registered
	// only when rate_limits.driver enables one.
	RateLimitKey = foundation.NewKey[*ratelimit.Store](string(RateLimitProvider))
	// LockoutKey resolves the configured login-lockout store; it is registered
	// only when lockouts.driver enables one.
	LockoutKey = foundation.NewKey[*lockout.Store](string(LockoutProvider))
)

// RateLimits returns the configured rate-limit store, or a missing fault that
// names services.rate_limits.driver when none is enabled.
//
// Example: store, err := services.RateLimits()
func (s *Services) RateLimits() (*ratelimit.Store, error) {
	if s == nil || s.rateLimits == nil {
		return nil, safeerror.NewFault(fault.Missing, "rate limiting is not configured; set services.rate_limits.driver to memory or redis")
	}
	return s.rateLimits, nil
}

// Lockouts returns the configured login-lockout store, or a missing fault that
// names services.lockouts.driver when none is enabled.
//
// Example: store, err := services.Lockouts()
func (s *Services) Lockouts() (*lockout.Store, error) {
	if s == nil || s.lockouts == nil {
		return nil, safeerror.NewFault(fault.Missing, "login lockout is not configured; set services.lockouts.driver to memory or redis")
	}
	return s.lockouts, nil
}

func (s ProtectionSettings) enabled() bool { return s.Driver != "" && s.Driver != NoProtection }

// validateProtection checks one block; field is its settings key.
func (p *Plan) validateProtection(field string, s ProtectionSettings) error {
	switch s.Driver {
	case "", NoProtection:
		return nil
	case MemoryProtection:
		if s.Connection != "" {
			return safeerror.NewFault(fault.Invalid, field+".connection applies only to the redis driver")
		}
		if s.Capacity <= 0 {
			return safeerror.NewFault(fault.Invalid, field+".capacity must be positive for the memory driver")
		}
	case RedisProtection:
		if _, err := p.redisReference(s.Connection); err != nil {
			return safeerror.WrapFault(fault.Missing, field+".connection does not select a configured Redis connection", err)
		}
	default:
		return safeerror.NewFault(fault.Invalid, field+".driver must be none, memory or redis")
	}
	return nil
}

// protectionRedisStores declares the Redis-backed blocks through the same path
// as WithRedisStores, which owns their construction and key inventory. A zero
// namespace keeps the keys of an application store with the default config.
func (p *Plan) protectionRedisStores() []RedisStore {
	var result []RedisStore
	if s := p.settings.RateLimits; s.Driver == RedisProtection {
		store := rateLimitStore(RateLimitKey, s.Connection, ratelimit.DefaultConfig(keyspace.Namespace{}))
		store.provider = RateLimitProvider
		result = append(result, store)
	}
	if s := p.settings.Lockouts; s.Driver == RedisProtection {
		store := lockoutStore(LockoutKey, s.Connection, lockout.DefaultConfig(keyspace.Namespace{}))
		store.provider = LockoutProvider
		result = append(result, store)
	}
	return result
}

// memoryProtection plans the owned memory authorities. The plan closes each
// one after every provider that requires the infrastructure services.
func (p *Plan) memoryProtection() {
	if s := p.settings.RateLimits; s.Driver == MemoryProtection {
		memoryStore(p, RateLimitProvider, RateLimitKey, func() (ratelimit.Backend, func() error, error) {
			backend, err := ratememory.New(s.Capacity, p.options.clock)
			if err != nil {
				return nil, nil, err
			}
			return backend, backend.Close, nil
		}, func(backend ratelimit.Backend) (*ratelimit.Store, error) {
			return ratelimit.NewStore(backend, ratelimit.DefaultConfig(p.settings.Namespace))
		})
	}
	if s := p.settings.Lockouts; s.Driver == MemoryProtection {
		memoryStore(p, LockoutProvider, LockoutKey, func() (lockout.Backend, func() error, error) {
			backend, err := lockoutmemory.New(s.Capacity, p.options.clock)
			if err != nil {
				return nil, nil, err
			}
			return backend, backend.Close, nil
		}, func(backend lockout.Backend) (*lockout.Store, error) {
			return lockout.NewStore(backend, lockout.DefaultConfig(p.settings.Namespace))
		})
	}
}

func memoryStore[B, S any](p *Plan, name foundation.ProviderID, key foundation.Key[S], open func() (B, func() error, error), build func(B) (S, error)) {
	owner := name + ".backend"
	backendKey := foundation.NewKey[*ownedAdapter[B]](string(owner))
	p.providers = append(p.providers, adapterModule(owner, backendKey, nil, func(foundation.Resolver) (*ownedAdapter[B], error) {
		backend, closeBackend, err := open()
		if err != nil {
			return nil, err
		}
		return &ownedAdapter[B]{value: backend, close: func(context.Context) error { return closeBackend() }}, nil
	}), foundation.Module{Name: name, Requires: []foundation.ProviderID{owner}, OnRegister: func(r *foundation.Registrar) error {
		return foundation.Factory(r, key, func(r foundation.Resolver) (S, error) {
			adapter, err := foundation.Resolve(r, backendKey)
			if err != nil {
				var zero S
				return zero, err
			}
			return build(adapter.value)
		})
	}})
}

func resolveProtection(r foundation.Resolver, s Settings, services *Services) error {
	var err error
	if s.RateLimits.enabled() {
		if services.rateLimits, err = foundation.Resolve(r, RateLimitKey); err != nil {
			return err
		}
	}
	if s.Lockouts.enabled() {
		if services.lockouts, err = foundation.Resolve(r, LockoutKey); err != nil {
			return err
		}
	}
	return nil
}
