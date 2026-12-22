package database

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"sort"
	"sync"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/statementmeta"
	"github.com/weiloon1234/Foundry-Go/internal/statementshape"
)

// StatementDetectorConfig bounds one test/request scope. Threshold is per shape.
// Example: c := database.DefaultStatementDetectorConfig().
type StatementDetectorConfig struct {
	// Threshold is how often one statement shape may run in a scope; a higher count is reported as a violation.
	// From 1 to 1,000,000; DefaultStatementDetectorConfig sets 10.
	Threshold int
	// MaxShapes is how many distinct shapes one scope counts, from 1 to 1,024; further shapes are not counted
	// and set StatementReport.Overflow. DefaultStatementDetectorConfig sets 128.
	MaxShapes int
}

// DefaultStatementDetectorConfig permits ten executions per shape and 128 shapes
// per scope. Example: limits := database.DefaultStatementDetectorConfig().
func DefaultStatementDetectorConfig() StatementDetectorConfig {
	return StatementDetectorConfig{10, 128}
}

// StatementDetector is an immutable, injected observer; scopes own all counters.
// Raw SQL is identified only by a private per-instance keyed fingerprint.
type StatementDetector struct {
	config StatementDetectorConfig
	key    [32]byte
	// installed is the detector a WithLimits view records its scopes for.
	installed *StatementDetector
}

func (c StatementDetectorConfig) validate() error {
	if c.Threshold < 1 || c.Threshold > 1000000 || c.MaxShapes < 1 || c.MaxShapes > 1024 {
		return safeerror.NewFault(fault.Invalid, "invalid statement detector limits")
	}
	return nil
}

// WithLimits returns a detector whose scopes use c and are observed by the pools
// that installed d, so one pool can serve scopes with different limits. Its
// scopes and d's replace each other on one context.
// Example: jobs, err := detector.WithLimits(database.StatementDetectorConfig{Threshold: 100, MaxShapes: 256}).
func (d *StatementDetector) WithLimits(c StatementDetectorConfig) (*StatementDetector, error) {
	if d == nil || d.config.Threshold < 1 {
		return nil, safeerror.NewFault(fault.Invalid, "statement detector is uninitialized")
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &StatementDetector{config: c, key: d.key, installed: d.scopeKey()}, nil
}

func (d *StatementDetector) scopeKey() *StatementDetector {
	if d.installed != nil {
		return d.installed
	}
	return d
}

// NewStatementDetector validates bounds and creates a private fingerprint key.
// Example: detector, err := database.NewStatementDetector(limits).
func NewStatementDetector(c StatementDetectorConfig) (*StatementDetector, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	d := &StatementDetector{config: c}
	if _, err := rand.Read(d.key[:]); err != nil {
		return nil, safeerror.NewFault(fault.Invalid, "statement detector entropy unavailable")
	}
	return d, nil
}

const maxStatementSites = 4

// statementKey counts executions under an allowance apart from the others, so a
// permitted loop neither hides nor consumes the ordinary threshold.
type statementKey struct {
	shape   string
	allowed bool
}

type statementCount struct {
	count        int
	threshold    int
	sites        []string
	siteOverflow bool
}

// StatementScope retains trusted compiler shapes or keyed fingerprints, never raw SQL.
type StatementScope struct {
	mu       sync.Mutex
	config   StatementDetectorConfig
	counts   map[statementKey]*statementCount
	overflow bool
}

// StatementViolation contains only compiler-owned text or an opaque fingerprint,
// counts and up to four source locations. CallSiteOverflow makes truncation explicit.
type StatementViolation struct {
	Shape            string
	Count, Threshold int
	CallSites        []string
	CallSiteOverflow bool
}

// StatementReport is an owned inspection snapshot. Either overflow flag means
// observation is incomplete, even when no retained shape exceeds its threshold.
type StatementReport struct {
	Violations       []StatementViolation
	Overflow         bool
	CallSiteOverflow bool
}

// Begin starts an isolated scope. Nested scopes replace their parent for this
// detector. Example: ctx, scope := detector.Begin(t.Context()).
func (d *StatementDetector) Begin(ctx context.Context) (context.Context, *StatementScope) {
	s := &StatementScope{config: d.config, counts: make(map[statementKey]*statementCount)}
	return context.WithValue(statementmeta.Enable(ctx), d.scopeKey(), s), s
}
func (d *StatementDetector) active(ctx context.Context) bool {
	s, _ := ctx.Value(d.scopeKey()).(*StatementScope)
	return s != nil
}

type statementAllowance struct{}

// AllowRepeatedStatements lets each shape executed with the returned context run
// up to limit times in one detector scope, when limit is above the configured
// threshold. Set it on the context of one request served in-process by a test
// (a test server does not receive the client's context), or around one bounded
// loop whose statements repeat by design. Executions without the returned context are
// counted apart, in their own place under MaxShapes, and keep the configured
// threshold. A nested call replaces the outer limit; one within the threshold
// ends the allowance. When one shape runs under several limits in a scope, the
// highest applies to their sum.
// Example: request = request.WithContext(database.AllowRepeatedStatements(request.Context(), 40)).
func AllowRepeatedStatements(ctx context.Context, limit int) context.Context {
	return context.WithValue(ctx, statementAllowance{}, limit)
}

// Observe is the raw observer integration. Without compiler-owned internal
// metadata, statement text can only become an opaque keyed fingerprint.
func (d *StatementDetector) Observe(ctx context.Context, event QueryEvent) { d.observe(ctx, event, "") }
func (d *StatementDetector) observe(ctx context.Context, event QueryEvent, site string) {
	s, _ := ctx.Value(d.scopeKey()).(*StatementScope)
	if s == nil || statementmeta.IsControl(ctx, event.Statement) {
		return
	}
	if site == "" {
		site = statementmeta.CallSite(ctx)
	}
	allowed, _ := ctx.Value(statementAllowance{}).(int)
	shape := statementmeta.Shape(ctx, event.Statement)
	if shape == "" || len(shape) > statementshape.MaxBytes {
		shape = "untrusted statement " + d.fingerprint(event.Statement)
	}
	key := statementKey{shape, allowed > s.config.Threshold}
	s.mu.Lock()
	defer s.mu.Unlock()
	counter, exists := s.counts[key]
	if !exists {
		if len(s.counts) >= s.config.MaxShapes {
			s.overflow = true
			return
		}
		counter = &statementCount{threshold: s.config.Threshold}
		s.counts[key] = counter
	}
	if key.allowed {
		counter.threshold = max(counter.threshold, allowed)
	}
	if counter.count < int(^uint(0)>>1) {
		counter.count++
	}
	for _, seen := range counter.sites {
		if site == seen {
			return
		}
	}
	if len(counter.sites) == maxStatementSites {
		counter.siteOverflow = true
		return
	}
	counter.sites = append(counter.sites, site)
}
func (d *StatementDetector) fingerprint(sql string) string {
	text, ok := statementshape.Normalize(sql)
	domain := "normalized\x00"
	if !ok {
		text = sql
		domain = "raw\x00"
	}
	h := hmac.New(sha256.New, d.key[:])
	h.Write([]byte(domain))
	// Even the fallback for oversized SQL has bounded temporary memory.
	var block [4096]byte
	for len(text) > 0 {
		n := copy(block[:], text)
		h.Write(block[:n])
		text = text[n:]
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// Report snapshots completed statements; close query rows before inspecting it.
// Example: report := scope.Report().
func (s *StatementScope) Report() StatementReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := StatementReport{Overflow: s.overflow}
	for key, c := range s.counts {
		r.CallSiteOverflow = r.CallSiteOverflow || c.siteOverflow
		if c.count > c.threshold {
			sites := append([]string(nil), c.sites...)
			sort.Strings(sites)
			r.Violations = append(r.Violations, StatementViolation{Shape: key.shape, Count: c.count, Threshold: c.threshold, CallSites: sites, CallSiteOverflow: c.siteOverflow})
		}
	}
	sort.Slice(r.Violations, func(i, j int) bool {
		a, b := r.Violations[i], r.Violations[j]
		return a.Shape < b.Shape || a.Shape == b.Shape && a.Threshold < b.Threshold
	})
	return r
}

// WithStatementDetector composes detection with the existing query observer.
// Install the same instance used to Begin scopes; omitted means no instrumentation.
// Example: database.WithStatementDetector(detector).
func WithStatementDetector(d *StatementDetector) Option {
	return func(s *poolSettings) error {
		if d == nil || d.config.Threshold < 1 {
			return safeerror.NewFault(fault.Invalid, "statement detector is uninitialized")
		}
		if s.statementDetector != nil {
			return safeerror.NewFault(fault.Invalid, "statement detector already configured")
		}
		s.statementDetector = d
		return nil
	}
}

// String returns a fixed label without exposing the detector's private fingerprint key.
func (*StatementDetector) String() string { return "database statement detector" }

// GoString returns a fixed label without exposing the detector's private fingerprint key.
func (*StatementDetector) GoString() string { return "database statement detector" }
