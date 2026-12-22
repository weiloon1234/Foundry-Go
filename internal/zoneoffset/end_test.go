package zoneoffset

import (
	"archive/zip"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// The rule of a zone describes the years after its last recorded transition. A
// search by End must advance through them, over the last day of a leap year too.
func TestEndAdvancesOverLeapYears(t *testing.T) {
	zones, err := zip.OpenReader(filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Skip("the toolchain's zone data is not available")
	}
	defer zones.Close()
	for _, name := range []string{"America/New_York", "America/Santiago", "Australia/Sydney", "Asia/Kuala_Lumpur"} {
		data, err := fs.ReadFile(zones, name)
		if err != nil {
			t.Fatal(err)
		}
		zone, err := time.LoadLocationFromTZData(name, data)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2027, time.June, 1, 0, 0, 0, 0, zone)
		steps := 0
		for at := start; at.Year() < 2037; steps++ {
			end, ok := End(at)
			if !ok || !end.IsZero() && (!end.After(at) || end.Location() != zone) || steps > 100 {
				t.Fatal(name, "does not advance at", at, "end", end, ok)
			}
			if end.IsZero() {
				break
			}
			_, offset := at.Zone()
			if _, last := end.Add(-time.Second).Zone(); last != offset {
				t.Fatal(name, "changes its offset before", end)
			}
			at = end
		}
	}
}
