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
	zones, err := zip.OpenReader(filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zones.Close()
	const name = "America/New_York"
	data, err := fs.ReadFile(zones, name)
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocationFromTZData(name, data)
	if err != nil {
		t.Fatal(err)
	}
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
