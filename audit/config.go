// Package audit records model history and typed domain events through the actual
// business transaction. Registration is explicit and never migrates storage.
package audit

import (
	"context"
	"fmt"

	"github.com/weiloon1234/Foundry-Go/audit/internal/prunearea"
	"github.com/weiloon1234/Foundry-Go/audit/record"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Area identifies an application audit namespace. It is attribution metadata,
// not an authorization boundary; applications authorize access to history.
type Area string

// Validate reports fault.Invalid unless the area is a semantic identifier.
func (a Area) Validate() error {
	if !identifier.Semantic(string(a)) {
		return safeerror.NewFault(fault.Invalid, "audit area requires a semantic identifier")
	}
	return nil
}

const (
	// DefaultMaxValueBytes is the 64 KiB per-value threshold used when
	// Config.MaxValueBytes is zero.
	DefaultMaxValueBytes = 64 << 10
	// ValueBytesFloor is the smallest nonzero Config.MaxValueBytes accepted.
	ValueBytesFloor = 256
	// ValueBytesCeiling is the largest Config.MaxValueBytes accepted, equal to the
	// most any one captured model value can keep before it becomes a digest.
	ValueBytesCeiling = record.MaxCapturedValueBytes
)

// Config is immutable after recorder construction. Zero RetentionDays disables
// configured pruning. The recorder never runs retention itself; an application's
// maintenance schedule applies it when that feature is enabled. A captured model
// value larger than MaxValueBytes (zero selects DefaultMaxValueBytes) is stored
// as a size and SHA-256 digest marker instead of failing the business write.
type Config struct {
	// Area is the namespace of audit writes and history reads when the context
	// selects none with WithArea. It is required and must be a semantic identifier.
	Area Area
	// RetentionDays is the age, in days of 24 hours, beyond which retention removes
	// entries. With zero, RetentionCutoff and PruneRetention return fault.Missing and
	// no scheduled audit pruning is registered; PruneBefore still works.
	RetentionDays uint16
	// MaxValueBytes is the largest captured model value, in bytes, stored whole.
	// Zero selects DefaultMaxValueBytes; other values must be from ValueBytesFloor
	// to ValueBytesCeiling. It does not apply to the subject key or action payloads.
	MaxValueBytes int
}

// DefaultConfig returns the application area and default per-value byte limit.
func DefaultConfig() Config {
	return Config{Area: "application", MaxValueBytes: DefaultMaxValueBytes}
}

// Validate checks the area and explicit value limit, returning fault.Invalid for invalid settings.
func (c Config) Validate() error {
	if err := c.Area.Validate(); err != nil {
		return err
	}
	if c.MaxValueBytes != 0 && (c.MaxValueBytes < ValueBytesFloor || c.MaxValueBytes > ValueBytesCeiling) {
		return safeerror.NewFault(fault.Invalid, "audit value limit is outside its supported bounds")
	}
	return nil
}

func (c Config) valueLimit() int {
	if c.MaxValueBytes == 0 {
		return DefaultMaxValueBytes
	}
	return c.MaxValueBytes
}

// Recorder has no independent resource lifetime or database pool. Its methods
// use caller-owned executors/transactions and are safe for concurrent operations.
type Recorder struct{ config Config }

// New validates config and returns a recorder that retains its value copy.
func New(config Config) (*Recorder, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Recorder{config: config}, nil
}

// Format writes a fixed label without exposing recorder configuration.
func (*Recorder) Format(state fmt.State, _ rune) { _, _ = state.Write([]byte("audit recorder")) }

type areaContextKey struct{}

// WithArea scopes subsequent audit writes/reads while retaining cancellation and
// attribution. It does not authenticate the caller or grant history access.
func WithArea(ctx context.Context, area Area) (context.Context, error) {
	if ctx == nil {
		return nil, safeerror.NewFault(fault.Invalid, "audit area requires a context")
	}
	if err := area.Validate(); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, areaContextKey{}, area), nil
}

func (r *Recorder) area(ctx context.Context) (Area, error) {
	if r == nil || ctx == nil {
		return "", safeerror.NewFault(fault.Invalid, "audit requires a recorder and context")
	}
	area, ok := ctx.Value(areaContextKey{}).(Area)
	if prunearea.Resolve(ctx, string(r.config.Area)) || !ok {
		area = r.config.Area
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return area, area.Validate()
}
