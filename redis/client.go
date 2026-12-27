package redis

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/frameworkadapter"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/startretry"
	"github.com/weiloon1234/Foundry-Go/pubsub"
)

// closingBit marks shutdown in Client.owners; the low bits count owned work.
const closingBit = int64(1) << 62

// Client owns its connections and bounded in-flight operations. A cache.Store
// borrows this client; it does not close it. Use Module for application ownership.
//
// The per-operation path uses atomics and a FIFO admission semaphore only; the
// mutex guards lifecycle transitions and the subscription registry.
type Client struct {
	config Config
	// owners counts every admitted operation, admission wait and live
	// subscription, plus closingBit once Close begins. Close drains it to zero.
	owners     atomic.Int64
	operations atomic.Int64
	slots      *admission.Semaphore
	// ready publishes raw: Start writes raw under mu before storing ready, and
	// operations read raw only after observing ready (or after draining).
	ready atomic.Bool
	// raw is a *driver.Client that driverOf reads. No field or method of an exported
	// type names a driver type that leads to that client: each package that imports
	// this one would compile thousands of functions of the driver again.
	raw any

	mu            sync.Mutex
	logger        *slog.Logger
	cancelStart   context.CancelFunc
	started       bool
	closing       bool
	startDone     chan struct{}
	startErr      error
	stopping      chan struct{}
	drainOnce     sync.Once
	drained       chan struct{}
	done          chan struct{}
	closeErr      error
	subscriptions map[*subscription]struct{}
	// hub is the shared subscription connection (see pubsub.go).
	hub *hub
}

// FoundryAdapter marks the client as framework-owned adapter I/O.
func (*Client) FoundryAdapter(frameworkadapter.Seal) {}

// Prepare snapshots validated configuration without I/O or background goroutines.
func Prepare(config Config) (*Client, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Client{config: config.snapshot(), slots: admission.New(config.MaxOperations), startDone: make(chan struct{}), stopping: make(chan struct{}), drained: make(chan struct{}), done: make(chan struct{}), subscriptions: make(map[*subscription]struct{})}, nil
}

// Open prepares and starts a client, closing all owned resources on startup error.
func Open(ctx context.Context, config Config) (*Client, error) {
	client, err := Prepare(config)
	if err != nil {
		return nil, err
	}
	if err = client.Start(ctx); err != nil {
		return nil, safeerror.Join("operation failed", err, client.Close(context.Background()))
	}
	return client, nil
}
func (c *Client) valid(ctx context.Context) error {
	if c == nil || c.done == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "Redis needs an initialized client and context")
	}
	return nil
}

// enter registers owned work unless shutdown has begun.
func (c *Client) enter() bool {
	for {
		state := c.owners.Load()
		if state&closingBit != 0 {
			return false
		}
		if c.owners.CompareAndSwap(state, state+1) {
			return true
		}
	}
}

// leave releases one owner and completes the drain after the last one.
func (c *Client) leave() {
	if c.owners.Add(-1) == closingBit {
		c.drainOnce.Do(func() { close(c.drained) })
	}
}

// Start checks connectivity and repeats the check for Config.StartupTimeout while Redis is
// away or still loads its data. The first caller owns that attempt; concurrent callers can
// cancel their wait. A failed start is terminal for this instance.
func (c *Client) Start(ctx context.Context) error {
	if err := c.valid(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return safeerror.NewFault(fault.Closed, "Redis client is closed")
	}
	if c.started {
		c.mu.Unlock()
		select {
		case <-c.startDone:
			return c.startErr
		default:
		}
		select {
		case <-c.startDone:
			return c.startErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	if !c.enter() {
		c.mu.Unlock()
		return safeerror.NewFault(fault.Closed, "Redis client is closed")
	}
	c.started = true
	c.mu.Unlock()
	defer c.leave()
	raw := driver.NewClient(driverOptions(c.config))
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	c.raw = raw
	c.cancelStart = cancel
	if c.closing {
		cancel()
	}
	logger := c.logger
	c.mu.Unlock()
	err := startretry.Check{
		Budget: c.config.StartupTimeout, Timeout: c.config.ConnectTimeout,
		Connect:  func(ctx context.Context) error { return raw.Ping(ctx).Err() },
		Classify: classify, Transient: transientStartFailure, Record: startupLog(ctx, logger),
	}.Run(starting)
	if err != nil {
		err = safeerror.Join("operation failed", err, classify(context.Background(), raw.Close()))
	}
	c.mu.Lock()
	if err != nil {
		c.raw = nil
	}
	if c.closing {
		err = safeerror.Join("operation failed", safeerror.NewFault(fault.Closed, "Redis client closed during startup"), err)
	}
	c.startErr = err
	c.ready.Store(err == nil)
	close(c.startDone)
	c.mu.Unlock()
	return err
}

// Ping verifies the running client under the same operation bounds as features.
func (c *Client) Ping(ctx context.Context) error {
	_, err := execute(ctx, c, func(ctx context.Context, raw *driver.Client) (any, error) { return nil, raw.Ping(ctx).Err() })
	return err
}

// driverOf returns the driver's client, or nil before Start and after a failed one.
func driverOf(c *Client) *driver.Client {
	raw, _ := c.raw.(*driver.Client)
	return raw
}

// execute admits one bounded command. A full MaxOperations bound queues in FIFO
// order for at most admission.Wait(OperationTimeout) and then returns
// fault.Overloaded; Close stops waiting callers with fault.Closed.
func execute(ctx context.Context, c *Client, operation func(context.Context, *driver.Client) (any, error)) (any, error) {
	if err := c.valid(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.enter() {
		return nil, safeerror.NewFault(fault.Closed, "Redis client is closed")
	}
	defer c.leave()
	if !c.ready.Load() {
		return nil, safeerror.NewFault(fault.Conflict, "Redis client has not started successfully")
	}
	if err := c.slots.Acquire(ctx, admission.Wait(c.config.OperationTimeout), c.stopping); err != nil {
		return nil, err
	}
	defer c.slots.Release()
	c.operations.Add(1)
	defer c.operations.Add(-1)
	operationCtx, cancel := context.WithTimeout(ctx, c.config.OperationTimeout)
	defer cancel()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	value, err := operation(operationCtx, driverOf(c))
	return value, classify(operationCtx, err)
}

// Close rejects new work and drains owned operations before closing connections.
// Caller cancellation only stops waiting; cleanup continues. In-flight commands
// retain their own bounded contexts. Close is safe to repeat concurrently.
func (c *Client) Close(ctx context.Context) error {
	if err := c.valid(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	if !c.closing {
		c.closing = true
		close(c.stopping)
		if c.cancelStart != nil {
			c.cancelStart()
		}
		previous := c.owners.Or(closingBit)
		for sub := range c.subscriptions {
			sub.stop(pubsub.ErrClosed)
		}
		if previous == 0 {
			c.drainOnce.Do(func() { close(c.drained) })
		}
		go func() {
			<-c.drained
			c.mu.Lock()
			raw := driverOf(c)
			c.mu.Unlock()
			var err error
			if raw != nil {
				err = classify(context.Background(), raw.Close())
			}
			c.mu.Lock()
			c.closeErr = err
			c.mu.Unlock()
			close(c.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-c.done:
		return c.closeError()
	default:
	}
	select {
	case <-c.done:
		return c.closeError()
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *Client) closeError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

// Done closes after all operations have drained and connections have closed.
// The zero client has no lifecycle and returns nil.
func (c *Client) Done() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.done
}

// Stats is a concurrent snapshot of owned operations and connection use.
type Stats struct {
	Open, Idle, Operations int
	// Subscriptions includes establishment/drain; SubscriptionConnections is the
	// driver's live dedicated connection count, separate from Open.
	Subscriptions, SubscriptionConnections int
	Ready, Closing                         bool
}

// Stats returns current operation, subscription, and pool counts, treating an uninitialized client as closing.
func (c *Client) Stats() Stats {
	if c == nil || c.done == nil {
		return Stats{Closing: true}
	}
	c.mu.Lock()
	value := Stats{Operations: int(c.operations.Load()), Subscriptions: len(c.subscriptions), Ready: c.ready.Load() && !c.closing, Closing: c.closing}
	raw := driverOf(c)
	c.mu.Unlock()
	if raw != nil {
		pool := raw.PoolStats()
		value.Open = int(pool.TotalConns)
		value.Idle = int(pool.IdleConns)
		value.SubscriptionConnections = int(pool.PubSubStats.Active)
	}
	return value
}
