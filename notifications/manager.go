package notifications

import (
	"context"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/sqlscope"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// Config configures notification persistence, clock, capacity, and timeout.
type Config struct {
	// Schema is the PostgreSQL schema holding the notification tables, a plain identifier; DefaultConfig uses
	// "public". Empty is refused.
	Schema string
	// Clock supplies the stored timestamps; nil is refused.
	Clock clock.Clock
	// MaxActive is how many manager and inbox operations run at once, from 1 to 1024 (default 128). A further
	// one waits briefly and then fails with fault.Overloaded.
	MaxActive int
	// Timeout bounds one operation, delivery of all its channels included. It must be positive and at most 10
	// minutes (default 1 minute).
	Timeout time.Duration
}

// DefaultConfig returns default notification schema, clock, capacity, and timeout settings.
func DefaultConfig() Config {
	return Config{Schema: "public", Clock: clock.System{}, MaxActive: 128, Timeout: time.Minute}
}

// Validate checks the schema, clock, concurrency bound, and operation timeout.
func (c Config) Validate() error {
	if !sqlname.Valid(c.Schema) || nilvalue.Is(c.Clock) || c.MaxActive < 1 || c.MaxActive > 1024 || c.Timeout <= 0 || c.Timeout > 10*time.Minute {
		return invalid()
	}
	return nil
}

// Manager borrows every dependency. It owns admission and active call lifetimes;
// Close cancels work and Done closes only after actual callback/resource exit.
// Never copy a Manager. Callbacks must honor cancellation and be concurrency-safe.
type Manager struct {
	db       *database.DB
	registry *Registry
	config   Config
	ctx      context.Context
	cancel   context.CancelFunc
	slots    *admission.Semaphore
	mu       sync.Mutex
	active   int
	closing  bool
	done     chan struct{}
}

// New validates dependencies and configuration and creates a manager borrowing the database.
func New(db *database.DB, registry *Registry, config Config) (*Manager, error) {
	if db == nil || registry == nil || registry.entries == nil {
		return nil, invalid()
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{db: db, registry: registry, config: config, ctx: ctx, cancel: cancel, slots: admission.New(config.MaxActive), done: make(chan struct{})}, nil
}

type operationKey struct{}
type operationFrame struct {
	manager *Manager
	parent  *operationFrame
	active  atomic.Bool
}

func (m *Manager) begin(ctx context.Context) (context.Context, func(), error) {
	if m == nil || m.done == nil || ctx == nil {
		return nil, nil, invalid()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil, nil, safeerror.NewFault(fault.Closed, "notification manager is closing")
	}
	// Waiters count as active so Done stays open until they are admitted or leave.
	m.active++
	m.mu.Unlock()
	nested := false
	for frame, _ := ctx.Value(operationKey{}).(*operationFrame); frame != nil; frame = frame.parent {
		nested = nested || frame.manager == m && frame.active.Load()
	}
	wait := admission.Wait(m.config.Timeout)
	if nested {
		wait = 0
	}
	if err := m.slots.Acquire(ctx, wait, m.ctx.Done()); err != nil {
		m.leave()
		return nil, nil, err
	}
	ctx, unlink := contextlink.Link(ctx, m.ctx)
	ctx, cancel := context.WithTimeout(ctx, m.config.Timeout)
	parent, _ := ctx.Value(operationKey{}).(*operationFrame)
	frame := &operationFrame{manager: m, parent: parent}
	frame.active.Store(true)
	ctx = context.WithValue(ctx, operationKey{}, frame)
	return ctx, func() {
		frame.active.Store(false)
		cancel()
		unlink()
		m.slots.Release()
		m.leave()
	}, nil
}
func (m *Manager) leave() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active--
	if m.closing && m.active == 0 {
		close(m.done)
	}
}

// Done returns the completion channel; a nil or uninitialized manager returns a closed channel.
func (m *Manager) Done() <-chan struct{} {
	if m == nil || m.done == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return m.done
}

// Close stops admission, cancels operations, and waits for active work. Waiting from the manager's
// active callback returns a cycle fault.
func (m *Manager) Close(ctx context.Context) error {
	if m == nil || m.done == nil || ctx == nil {
		return invalid()
	}
	for frame, _ := ctx.Value(operationKey{}).(*operationFrame); frame != nil; frame = frame.parent {
		if frame.manager == m && frame.active.Load() {
			return safeerror.NewFault(fault.Cycle, "notification callback cannot wait for itself")
		}
	}
	m.mu.Lock()
	if !m.closing {
		m.closing = true
		m.cancel()
		if m.active == 0 {
			close(m.done)
		}
	}
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	default:
	}
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Format writes a fixed label without exposing manager data.
func (*Manager) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("notification manager")) }
func (m *Manager) within(ctx context.Context, fn func(*database.Tx) error) error {
	return m.db.Transaction(ctx, func(tx *database.Tx) error {
		if err := sqlscope.SetLocal(ctx, tx, m.config.Schema); err != nil {
			return err
		}
		return fn(tx)
	}, database.TxOptions{Isolation: database.ReadCommitted})
}
func (m *Manager) now() (temporal.DateTime, error) {
	now, err := temporal.NewDateTime(m.config.Clock.Now().UTC().Truncate(time.Microsecond))
	if err != nil || now.IsZero() {
		return temporal.DateTime{}, invalid()
	}
	return now, nil
}
