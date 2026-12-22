package schedule

import (
	"cmp"
	"slices"
	"time"
)

// Description contains timing and execution policy without callback references,
// coordination ownership or task history. Interval anchors are explicit UTC.
// The calendar filters Days, Between and LastDayOfMonth are not included, so
// Expression alone can list more occurrences than the schedule admits.
type Description struct {
	// ID is the identifier of the described schedule.
	ID ID `json:"id"`
	// Expression is the cron expression with single spaces, or the period text of an interval, such as "1h0m0s".
	Expression string `json:"expression"`
	// TimeZone is the zone of a cron expression, or "UTC" for an interval.
	TimeZone string `json:"time_zone"`
	// Interval is the period of an interval schedule in JSON nanoseconds; zero, and omitted, for cron.
	Interval time.Duration `json:"interval,omitzero"`
	// Anchor is the UTC instant interval occurrences are aligned to; zero, and omitted, for cron.
	Anchor time.Time `json:"anchor,omitzero"`
	// Timeout is the deadline of one run, encoded in JSON as nanoseconds.
	Timeout time.Duration `json:"timeout"`
	// WithoutOverlap reports that a run does not start while an earlier run of the schedule is active.
	WithoutOverlap bool `json:"without_overlap"`
	// OverlapTTL is the overlap lease duration in JSON nanoseconds; it is set even without WithoutOverlap.
	OverlapTTL time.Duration `json:"overlap_ttl"`
	// Environments lists where the schedule runs; empty means every environment.
	Environments []string `json:"environments"`
	// CatchUp is the replay policy for missed occurrences; zero means they are skipped.
	CatchUp CatchUp `json:"catch_up"`
}

// Describe returns owned descriptions sorted by schedule ID, without inspecting runtime state.
func (r *Registry) Describe() []Description {
	if r == nil {
		return nil
	}
	result := make([]Description, 0, len(r.entries))
	for _, entry := range r.entries {
		result = append(result, Description{ID: entry.id, Expression: entry.spec.String(), TimeZone: entry.spec.TimeZone(), Interval: entry.spec.interval, Anchor: entry.spec.anchor, Timeout: entry.options.Timeout, WithoutOverlap: entry.options.WithoutOverlap, OverlapTTL: entry.options.OverlapTTL, Environments: slices.Clone(entry.options.Environments), CatchUp: entry.options.CatchUp})
	}
	slices.SortFunc(result, func(a, b Description) int { return cmp.Compare(a.ID, b.ID) })
	return result
}

// Describe reads immutable declarations; it does not inspect leases or run work.
func (s *Scheduler) Describe() []Description {
	if s == nil {
		return nil
	}
	return s.registry.Describe()
}
