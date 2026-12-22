package http

import (
	"math"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// FileResponseLimits bounds a file representation and native range parsing.
// Unseekable streams use Bytes; only seekable downloads parse ranges.
// These limits are independent of buffered JSON response limits. Buffering does
// not grow with Bytes: the response streams through the native fixed copy buffer.
type FileResponseLimits struct {
	// Bytes is the largest file or stream sent, and must be positive; a larger one fails as an internal error, or
	// aborts the connection once the response has started.
	Bytes int64
	// Ranges is the most byte ranges one Range header may request, 1 to 128; more is refused with BadRequest.
	Ranges int
	// RangeBytes is the longest accepted Range header value in bytes, 1 to 65536; longer is refused with BadRequest.
	RangeBytes int
}

// DefaultFileResponseLimits returns a one-gigabyte body limit with at most 16 ranges
// and 4096 range-header bytes.
func DefaultFileResponseLimits() FileResponseLimits {
	return FileResponseLimits{Bytes: 1 << 30, Ranges: 16, RangeBytes: 4096}
}

// Validate checks body and range bounds and rejects limits that could overflow range
// arithmetic.
func (l FileResponseLimits) Validate() error {
	if l.Bytes <= 0 || l.Ranges <= 0 || l.Ranges > 128 || l.RangeBytes <= 0 || l.RangeBytes > 65536 {
		return safeerror.NewFault(fault.Invalid, "invalid file response limits")
	}
	// Keep the native sum of ranges and multipart framing representable even
	// when an application configures extraordinarily large virtual sources.
	if l.Bytes > math.MaxInt64/int64(l.Ranges+1) {
		return safeerror.NewFault(fault.Invalid, "file response limits exceed safe range arithmetic")
	}
	return nil
}

// Count before the native parser can allocate per-range structures. Syntax and
// satisfiability remain native HTTP semantics. Duplicated range headers are
// rejected instead of silently choosing one of several competing declarations.
func (l FileResponseLimits) checkRange(values []string) error {
	if len(values) > 1 {
		return BadRequest.WithCause(nil)
	}
	if len(values) == 0 || values[0] == "" {
		return nil
	}
	if len(values[0]) > l.RangeBytes || strings.Count(values[0], ",") >= l.Ranges {
		return BadRequest.WithCause(nil)
	}
	return nil
}
