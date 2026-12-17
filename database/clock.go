package database

import (
	"log/slog"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Option configures application-owned database runtime dependencies separately
// from connection bounds and adapter credentials.
type Option func(*poolSettings) error

type poolSettings struct {
	clock             clock.Clock
	clockSet          bool
	read              *readPoolSettings
	connectionLimit   int
	queryObserver     QueryObserver
	statementDetector *StatementDetector
	slowLogger        *slog.Logger
	startupLogger     *slog.Logger
	slowThreshold     time.Duration
	stickyWindow      time.Duration
	encryption        *encryption.Keyring
}

// WithClock injects model lifecycle time. Direct Open/Prepare calls default to
// clock.System; database Modules inherit the application's clock unless this
// option supplies an explicit override. Connection and cleanup deadlines always
// use real context deadlines. The source must be safe for concurrent use.
func WithClock(source clock.Clock) Option {
	return func(settings *poolSettings) error {
		if source == nil {
			return safeerror.NewFault(fault.Invalid, "database clock cannot be nil")
		}
		settings.clock, settings.clockSet = source, true
		return nil
	}
}

func configurePool(options []Option) (poolSettings, error) {
	settings := poolSettings{clock: clock.System{}}
	for _, option := range options {
		if option == nil {
			return poolSettings{}, safeerror.NewFault(fault.Invalid, "database option cannot be nil")
		}
		if err := option(&settings); err != nil {
			return poolSettings{}, err
		}
	}
	return settings, nil
}

// bindRuntimeClock completes module time ownership before startup. A prepared
// module cannot be started by another provider before its own boot callback.
func (db *DB) bindRuntimeClock(source clock.Clock) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closing || db.startAttempted || db.clockBound {
		return safeerror.NewFault(fault.Closed, "database clock binding is frozen")
	}
	if source == nil {
		return safeerror.NewFault(fault.Invalid, "application clock cannot be nil")
	}
	if !db.clockExplicit {
		db.timeSource = source
	}
	db.clockBound = true
	return nil
}

// Clock returns the pool's application time source. A prepared Module inherits
// its application source during boot; after Start it never replaces that source.
// Reading the clock does not acquire a connection or extend resource ownership.
func (db *DB) Clock() clock.Clock {
	if db.frozen.Load() {
		return db.timeSource
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.timeSource
}

// Clock retains the owning pool's time source on a connection-scoped session.
func (s *Session) Clock() clock.Clock { return s.timeSource }

// Clock retains the actual transaction owner's time source through savepoints
// and custom transactor wrappers. Its time is not frozen at transaction start.
func (tx *Tx) Clock() clock.Clock { return tx.timeSource }

// ClockOf returns the application time source of the pool behind executor, for
// code that receives only an Executor, such as a datatable request filter. DB,
// Session, Tx and PrimaryExecutor carry one; any other executor is refused.
//
// Example: source, err := database.ClockOf(db)
func ClockOf(executor Executor) (clock.Clock, error) {
	switch owner := executor.(type) {
	case *DB:
		if owner != nil {
			return owner.Clock(), nil
		}
	case *Session:
		if owner != nil {
			return owner.Clock(), nil
		}
	case *Tx:
		if owner != nil {
			return owner.Clock(), nil
		}
	case PrimaryExecutor:
		if source := owner.Clock(); source != nil {
			return source, nil
		}
	}
	return nil, safeerror.NewFault(fault.Invalid, "database executor has no application clock")
}
