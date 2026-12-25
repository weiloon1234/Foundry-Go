package schedule_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

func TestCalendarDSTAndExplicitTimeZones(t *testing.T) {
	zone, err := temporal.ParseTimeZone("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ expression, after, want string }{
		{"30 2 * * *", "2026-03-08T06:59:00Z", "2026-03-09T06:30:00Z"},
		{"30 1 * * *", "2026-11-01T05:00:00Z", "2026-11-01T05:30:00Z"},
		{"30 1 * * *", "2026-11-01T05:30:00Z", "2026-11-01T06:30:00Z"},
		{"0 0 29 FEB *", "2026-01-01T00:00:00Z", "2028-02-29T05:00:00Z"},
	} {
		t.Run(tc.after+tc.expression, func(t *testing.T) {
			spec, err := schedule.ParseCron(tc.expression, zone)
			if err != nil {
				t.Fatal(err)
			}
			after, err := time.Parse(time.RFC3339, tc.after)
			if err != nil {
				t.Fatal(err)
			}
			next, err := spec.Next(after)
			if err != nil || next.Format(time.RFC3339) != tc.want {
				t.Fatal(next, err)
			}
		})
	}
	for _, expression := range []string{"", "0 *", "*/0 * * * *", "0 0 31 FEB *", "0 0 * * 7", "0,,1 * * * *", "@daily", "TZ=UTC", "CRON_TZ=UTC 0 0 * * *", "0 0 0 * * * 2026"} {
		if _, err := schedule.ParseCron(expression, time.UTC); !errors.Is(err, fault.Invalid) {
			t.Fatalf("accepted %q: %v", expression, err)
		}
	}
	for _, zone := range []*time.Location{nil, time.Local} {
		if _, err := schedule.ParseCron("0 * * * *", zone); !errors.Is(err, fault.Invalid) {
			t.Fatal(err)
		}
	}
}

func TestIntervalsAreAnchoredAndPreserveMillisecondPrecision(t *testing.T) {
	anchor := time.Date(2026, 9, 16, 1, 2, 3, 4*int(time.Millisecond), time.UTC)
	spec, err := schedule.IntervalFrom(1500*time.Millisecond, anchor)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ after, want time.Time }{
		{anchor.Add(-time.Second), anchor},
		{anchor, anchor.Add(1500 * time.Millisecond)},
		{anchor.Add(1500*time.Millisecond - time.Nanosecond), anchor.Add(1500 * time.Millisecond)},
		{anchor.Add(3 * time.Second), anchor.Add(4500 * time.Millisecond)},
	} {
		next, err := spec.Next(tc.after)
		if err != nil || !next.Equal(tc.want) {
			t.Fatal(next, err)
		}
	}
	if _, err := schedule.Interval(time.Nanosecond); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	if _, err := schedule.IntervalFrom(time.Second, anchor.Add(time.Nanosecond)); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	if _, err := (schedule.Spec{}).Next(anchor); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}

func TestDeclarationConvenienceAndFrozenOptions(t *testing.T) {
	handler := func(context.Context, schedule.Invocation) error { return nil }
	d, err := schedule.DailyAt("daily.report", "03:05", time.UTC, handler)
	if err != nil {
		t.Fatal(err)
	}
	if d.Spec().String() != "0 5 3 * * *" {
		t.Fatal(d.Spec())
	}
	options := schedule.DefaultOptions()
	options.Environments = []string{"production"}
	d, err = d.With(options)
	if err != nil {
		t.Fatal(err)
	}
	options.Environments[0] = "changed"
	copy := d.Options()
	copy.Environments[0] = "also-changed"
	if d.Options().Environments[0] != "production" {
		t.Fatal("declaration retained caller options")
	}
	if _, err := schedule.NewRegistry(d, d); !errors.Is(err, fault.Duplicate) {
		t.Fatal(err)
	}
	if _, err := schedule.DailyAt("daily.report", "3:05", time.UTC, handler); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	options.CatchUp = schedule.CatchUp{Window: time.Hour}
	if _, err := d.With(options); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
}

// Santiago skips 00:00 on 2026-09-06, Cairo on 2026-04-24 and Beirut on
// 2026-03-29, so those dates start at 01:00.
func TestCronHoldsWhereDaylightSavingSkipsOrRepeatsMidnight(t *testing.T) {
	for _, tc := range []struct{ zone, expression, after, want string }{
		// Saturday noon: Sunday must not run in its place.
		{"America/Santiago", "0 0 12 * * SAT", "2026-09-05T16:00:00Z", "2026-09-12T15:00:00Z"},
		{"America/Santiago", "0 0 12 5 * *", "2026-09-05T16:00:00Z", "2026-10-05T15:00:00Z"},
		// The date without a midnight is still a selected date.
		{"America/Santiago", "0 0 12 * * SUN", "2026-09-05T16:00:00Z", "2026-09-06T15:00:00Z"},
		{"Africa/Cairo", "0 0 12 * * FRI", "2026-04-23T10:00:00Z", "2026-04-24T09:00:00Z"},
		{"Africa/Cairo", "0 0 12 * * FRI", "2026-04-24T09:00:00Z", "2026-05-01T09:00:00Z"},
		{"Africa/Cairo", "0 0 12 24 4 *", "2025-12-01T00:00:00Z", "2026-04-24T09:00:00Z"},
		{"Asia/Beirut", "0 30 1 * * SUN", "2026-03-28T12:00:00Z", "2026-03-28T22:30:00Z"},
		// Its missing hour never runs.
		{"Africa/Cairo", "0 0 0 * * FRI", "2026-04-23T10:00:00Z", "2026-04-30T21:00:00Z"},
		// The Azores set the clock from 01:00 to 00:00 on 2024-10-27: midnight runs twice.
		{"Atlantic/Azores", "0 0 0 * * *", "2024-10-26T12:00:00Z", "2024-10-27T00:00:00Z"},
		{"Atlantic/Azores", "0 0 0 * * *", "2024-10-27T00:00:00Z", "2024-10-27T01:00:00Z"},
		{"Atlantic/Azores", "0 0 0 * * *", "2024-10-27T01:00:00Z", "2024-10-28T01:00:00Z"},
	} {
		t.Run(tc.zone+" "+tc.expression+" "+tc.after, func(t *testing.T) {
			zone, err := temporal.ParseTimeZone(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := schedule.ParseCron(tc.expression, zone)
			if err != nil {
				t.Fatal(err)
			}
			after, err := time.Parse(time.RFC3339, tc.after)
			if err != nil {
				t.Fatal(err)
			}
			next, err := spec.Next(after)
			if err != nil || next.Format(time.RFC3339) != tc.want {
				t.Fatal(next, err)
			}
		})
	}
}

// Every selected date runs once at noon, in each zone that skips a midnight.
func TestCronVisitsEverySelectedDate(t *testing.T) {
	for _, name := range []string{"Africa/Cairo", "Asia/Beirut", "America/Santiago", "America/Havana", "Atlantic/Azores", "Asia/Kuala_Lumpur", "Australia/Lord_Howe"} {
		zone, err := temporal.ParseTimeZone(name)
		if err != nil {
			t.Fatal(err)
		}
		for weekday := time.Sunday; weekday <= time.Saturday; weekday++ {
			spec, err := schedule.ParseCron(fmt.Sprintf("0 0 12 * * %d", weekday), zone)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, zone)
			for day := range 730 {
				want := time.Date(2026, 1, 1+day, 12, 0, 0, 0, zone)
				if want.Weekday() != weekday {
					continue
				}
				if at, err = spec.Next(at); err != nil || !at.Equal(want) {
					t.Fatal(name, weekday, "got", at.In(zone), "want", want, err)
				}
			}
		}
	}
}
