package schedule

import (
	"archive/zip"
	"context"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/temporal"
)

func TestCalendarCatchUpIgnoresPastZoneBoundary(t *testing.T) {
	const name = "America/New_York"
	zone := bundledZone(t, name)
	d, err := EveryMinute("filtered.year.end", zone, func(context.Context, Invocation) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	from, err := temporal.ParseTime("09:00:00")
	if err != nil {
		t.Fatal(err)
	}
	to, err := temporal.ParseTime("17:00:00")
	if err != nil {
		t.Fatal(err)
	}
	d.options.Between = Between(from, to)
	d.options.CatchUp = CatchUp{Window: 2 * time.Minute, Max: 1}
	now := time.Date(2028, time.December, 31, 1, 0, 0, 0, zone)
	first, err := d.spec.Next(catchUpStart(now, d.options.CatchUp.Window))
	if err != nil {
		t.Fatal(err)
	}

	type selection struct {
		due     []time.Time
		dropped int
		err     error
	}
	done := make(chan selection, 1)
	go func() {
		due, _, dropped, err := recentOccurrences(d, first, now, d.options.CatchUp.Max)
		done <- selection{due, dropped, err}
	}()
	select {
	case result := <-done:
		if result.err != nil || len(result.due) != 0 || result.dropped != 0 {
			t.Fatal("expected every occurrence in the catch-up window to be filtered", result)
		}
	case <-time.After(time.Second):
		t.Fatal("catch-up did not finish after reaching a past zone boundary")
	}
}

// A search over the last day of a leap year ends, also for a zone file whose
// rule describes that year.
func TestCalendarSearchCrossesTheEndOfALeapYear(t *testing.T) {
	zone := bundledZone(t, "America/New_York")
	for _, test := range []struct{ expression, after, want string }{
		{"0 0 9 * * *", "2028-12-30T15:00:00Z", "2028-12-31T14:00:00Z"},
		{"0 0 9 * * *", "2028-12-31T20:00:00Z", "2029-01-01T14:00:00Z"},
		{"0 0 12 1 7 *", "2028-08-01T00:00:00Z", "2029-07-01T16:00:00Z"},
	} {
		spec, err := ParseCron(test.expression, zone)
		if err != nil {
			t.Fatal(err)
		}
		after, err := time.Parse(time.RFC3339, test.after)
		if err != nil {
			t.Fatal(err)
		}
		type occurrence struct {
			at  time.Time
			err error
		}
		done := make(chan occurrence, 1)
		go func() {
			at, err := spec.Next(after)
			done <- occurrence{at, err}
		}()
		select {
		case next := <-done:
			if next.err != nil || next.at.Format(time.RFC3339) != test.want {
				t.Fatal(test.expression, "after", test.after, "got", next.at, next.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal(test.expression, "after", test.after, "never ended")
		}
	}
}

// bundledZone prefers the toolchain's own zone file, whose bounds past its last
// recorded transition are what the search must survive; a build without a
// toolchain root (trimmed paths) uses the system's zone data instead.
func bundledZone(t *testing.T, name string) *time.Location {
	t.Helper()
	if zones, err := zip.OpenReader(filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip")); err == nil {
		defer zones.Close()
		if data, err := fs.ReadFile(zones, name); err == nil {
			if zone, err := time.LoadLocationFromTZData(name, data); err == nil {
				return zone
			}
		}
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return zone
}
