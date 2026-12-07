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
