package temporal

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/textvalue"
	"github.com/weiloon1234/Foundry-Go/internal/zoneoffset"
)

// LocalDateTime preserves a calendar date and wall time at microsecond precision
// without assuming any timezone. Zero is absent. Converting to an instant requires
// an explicit zone.
type LocalDateTime struct {
	date  Date
	clock Time
}

// NewLocalDateTime combines a present calendar date with a wall-clock time.
func NewLocalDateTime(date Date, clock Time) (LocalDateTime, error) {
	if date.IsZero() {
		return LocalDateTime{}, safeerror.NewFault(fault.Invalid, "local date-time requires a date")
	}
	return LocalDateTime{date, clock}, nil
}

// ParseLocalDateTime parses local date and time fields separated by T or a space.
func ParseLocalDateTime(text string) (LocalDateTime, error) {
	if len(text) < 19 || (text[10] != 'T' && text[10] != ' ') {
		return LocalDateTime{}, safeerror.NewFault(fault.Invalid, "expected local YYYY-MM-DDTHH:MM:SS")
	}
	date, err := ParseDate(text[:10])
	if err != nil {
		return LocalDateTime{}, err
	}
	clock, err := ParseTime(text[11:])
	if err != nil {
		return LocalDateTime{}, err
	}
	return NewLocalDateTime(date, clock)
}

// Date returns the calendar date component.
func (v LocalDateTime) Date() Date { return v.date }

// Time returns the wall-clock time component.
func (v LocalDateTime) Time() Time { return v.clock }

// IsZero reports whether the local date-time is absent.
func (v LocalDateTime) IsZero() bool { return v.date.IsZero() }

// String returns date and time fields separated by T without a time zone.
func (v LocalDateTime) String() string { return v.date.String() + "T" + v.clock.String() }

// Add adds a duration to wall-clock fields, rejecting an absent value or unsupported result year.
func (v LocalDateTime) Add(duration time.Duration) (LocalDateTime, error) {
	if v.IsZero() {
		return LocalDateTime{}, safeerror.NewFault(fault.Invalid, "local date-time is absent")
	}
	wall := v.wall().Add(duration)
	date, err := NewDate(wall.Year(), wall.Month(), wall.Day())
	if err != nil {
		return LocalDateTime{}, err
	}
	clock, _ := NewTime(wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond())
	return NewLocalDateTime(date, clock)
}
func (v LocalDateTime) wall() time.Time { return v.date.wall().Add(time.Duration(v.clock.nanos)) }

// In resolves a unique instant. DST gaps fail with Invalid; repeated wall times
// fail with Conflict. Supply an explicit offset to ParseDateTime to disambiguate.
// Zone offsets outside +/-24 hours are rejected; standard IANA zones fit within
// this bound. No machine-local timezone or arbitrary DST choice is used.
func (v LocalDateTime) In(zone *time.Location) (DateTime, error) {
	if zone == nil || v.IsZero() {
		return DateTime{}, safeerror.NewFault(fault.Invalid, "local date-time and timezone are required")
	}
	wall := v.wall()
	var match time.Time
	matched, ambiguous := false, false
	err := eachOffset(wall, zone, func(_, _ time.Time, offset time.Duration) bool {
		candidate := wall.Add(-offset)
		if _, actual := candidate.In(zone).Zone(); time.Duration(actual)*time.Second != offset {
			return true
		}
		ambiguous = matched && !match.Equal(candidate)
		match, matched = candidate, true
		return !ambiguous
	})
	if err != nil {
		return DateTime{}, err
	}
	if ambiguous {
		return DateTime{}, safeerror.NewFault(fault.Conflict, "local date-time is ambiguous in this timezone")
	}
	if !matched {
		return DateTime{}, safeerror.NewFault(fault.Invalid, "local date-time does not exist in this timezone")
	}
	return NewDateTime(match)
}

// startIn returns the first instant of the date in zone: local midnight, the
// earlier one where the clock repeats it, or the first instant after the change
// where the clock skips it.
func (d Date) startIn(zone *time.Location) (DateTime, error) {
	midnight := d.wall()
	var first time.Time
	found := false
	err := eachOffset(midnight, zone, func(from, until time.Time, offset time.Duration) bool {
		first = midnight.Add(-offset)
		if first.Before(from) {
			first = from
		}
		found = (until.IsZero() || first.Before(until)) && first.Add(offset).Before(midnight.Add(24*time.Hour))
		return !found
	})
	if err != nil {
		return DateTime{}, err
	}
	if !found {
		return DateTime{}, safeerror.NewFault(fault.Invalid, "local date does not exist in this timezone")
	}
	return NewDateTime(first)
}

// eachOffset visits in time order every UTC offset that zone uses within a day of
// the wall time, with the instants between which it applies, until visit returns
// false. Until is zero for an offset that never ends.
func eachOffset(wall time.Time, zone *time.Location, visit func(from, until time.Time, offset time.Duration) bool) error {
	end := wall.Add(24 * time.Hour)
	for from, steps := wall.Add(-24*time.Hour), 0; !from.After(end); steps++ {
		if steps >= 256 {
			return safeerror.NewFault(fault.Invalid, "timezone has excessive transitions")
		}
		local := from.In(zone)
		_, offset := local.Zone()
		if offset < -24*3600 || offset > 24*3600 {
			return safeerror.NewFault(fault.Invalid, "timezone offset exceeds supported bounds")
		}
		until, ok := zoneoffset.End(local)
		if !ok {
			return safeerror.NewFault(fault.Invalid, "invalid timezone transition")
		}
		if !visit(from, until, time.Duration(offset)*time.Second) || until.IsZero() {
			return nil
		}
		from = until
	}
	return nil
}

// MarshalText encodes the local date-time as text, rejecting an absent value.
func (v LocalDateTime) MarshalText() ([]byte, error) {
	if v.IsZero() {
		return nil, safeerror.NewFault(fault.Invalid, "local date-time is absent")
	}
	return []byte(v.String()), nil
}

// UnmarshalText parses local date-time text, replacing the receiver only on success.
func (v *LocalDateTime) UnmarshalText(data []byte) error {
	parsed, err := ParseLocalDateTime(string(data))
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}

// UnmarshalJSON decodes a JSON local date-time, replacing the receiver only on success.
func (v *LocalDateTime) UnmarshalJSON(data []byte) error {
	parsed, err := textvalue.Decode(data, ParseLocalDateTime)
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}
