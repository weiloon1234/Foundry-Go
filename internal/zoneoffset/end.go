// Package zoneoffset finds how long the UTC offset of a zoned time applies.
package zoneoffset

import "time"

// End returns the time after local at which its UTC offset may change, in the
// same location, or the zero time when it never does. It reports false for zone
// data that does not advance, which a caller must not search further.
func End(local time.Time) (time.Time, bool) {
	_, end := local.ZoneBounds()
	if end.IsZero() || end.After(local) {
		return end, true
	}
	// Go before 1.27.5 ends the last interval that a zone's rule describes after
	// 365 days, also in a leap year. The offset applies until the next UTC year.
	day := local.UTC()
	next := time.Date(day.Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
	if day.YearDay() != 366 || !end.Equal(next.Add(-24*time.Hour)) {
		return time.Time{}, false
	}
	return next.In(local.Location()), true
}
