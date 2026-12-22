package logging

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// RotationConfig controls file sinks. A nonempty file rolls over before a write
// on a new day in the sink's timezone or when that write would exceed MaxBytes. Zero limits select
// defaults; Disabled explicitly opts into externally managed append-only files.
// MaxFiles counts archives, excluding the active file. Retention uses archive time.
type RotationConfig struct {
	// MaxBytes is the file size limit in bytes: 1 byte to 1 GiB, zero for 20 MiB. A single record above it is rejected.
	MaxBytes int64
	// MaxFiles is the number of archives kept beside the active file: 1 to 1,000, zero for 14.
	MaxFiles int
	// MaxAge is how long an archive is kept before a cleanup removes it: 1 second to 365 days, zero for 14 days.
	MaxAge time.Duration
	// Disabled appends to one file with no rollover, retention or rotation lock, for externally managed files. Such a
	// sink offers no log file controls.
	Disabled bool
}

// DefaultRotationConfig returns default rotation size, file count, and age limits.
func DefaultRotationConfig() RotationConfig {
	return RotationConfig{MaxBytes: 20 << 20, MaxFiles: 14, MaxAge: 14 * 24 * time.Hour}
}

func (c RotationConfig) resolved() RotationConfig {
	defaults := DefaultRotationConfig()
	if c.MaxBytes == 0 {
		c.MaxBytes = defaults.MaxBytes
	}
	if c.MaxFiles == 0 {
		c.MaxFiles = defaults.MaxFiles
	}
	if c.MaxAge == 0 {
		c.MaxAge = defaults.MaxAge
	}
	return c
}

// Validate resolves defaults and checks rotation limits are positive and bounded.
func (c RotationConfig) Validate() error {
	c = c.resolved()
	if c.MaxBytes < 1 || c.MaxBytes > 1<<30 || c.MaxFiles < 1 || c.MaxFiles > 1000 || c.MaxAge < time.Second || c.MaxAge > 365*24*time.Hour {
		return safeerror.NewFault(fault.Invalid, "log rotation limits must be bounded and positive")
	}
	return nil
}
