package schedule

import "time"

// clockStep separates a small correction of the clock from a clock that was wrong.
const clockStep = time.Minute

// passage knows which scheduler time already had its turn. A clock that ran ahead
// and is corrected back goes through that time a second time, and an occurrence
// in it must not run again. Time that this process cannot vouch for counts too:
// before its term another process may have led with the same wrong clock.
type passage struct {
	last  time.Time // latest reading of a term
	term  time.Time // first reading of the term
	since time.Time // first reading after the latest step, or of the term
	// before is the latest of these: the start of the term, the last reading before a
	// step ahead, and the end of an older span that has passed.
	before time.Time
	// from and to enclose the time ahead of a corrected clock that had its turn. Up to
	// unknown it did so before a term of this process, so nothing here tells what ran.
	from, to, unknown time.Time
}

// begin starts a term at now and returns how far the clock went back since the
// last one, or zero. This process knows what had its turn in its last term.
func (p *passage) begin(now time.Time, grace time.Duration) (back time.Duration) {
	if now.Before(p.last) {
		back = p.advance(now, grace)
	}
	p.last, p.term, p.since, p.before = now, now, now, now
	return back
}

// advance moves a term to now and returns how far the clock went back, or zero.
// After a step ahead, an occurrence up to grace older than the reading can run.
func (p *passage) advance(now time.Time, grace time.Duration) time.Duration {
	step := now.Sub(p.last)
	switch {
	case step > clockStep:
		p.before, p.since = p.last, now
	case step < 0:
		from := p.since.Add(-grace)
		if now.Before(p.before) {
			from = now.Add(time.Nanosecond)
		}
		if p.to.After(now) {
			if p.from.Before(from) {
				from = p.from
			}
		} else {
			p.before = later(p.before, p.to)
		}
		if now.Before(p.term) {
			p.unknown = later(p.unknown, p.term)
		}
		p.from, p.to, p.since = from, later(p.last, p.to), now
	}
	p.last = now
	return max(0, -step)
}

// passed reports that an occurrence ahead of a corrected clock, and not after until,
// had its turn. until is to or unknown.
func (p *passage) passed(at, until time.Time) bool { return !at.Before(p.from) && !at.After(until) }

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
