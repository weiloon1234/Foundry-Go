package schedule_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// wrongClock is off by a duration that a test changes, as a server's clock is
// before the time service corrects it.
type wrongClock struct{ off atomic.Int64 }

func (c *wrongClock) Now() time.Time              { return time.Now().Add(time.Duration(c.off.Load())) }
func (c *wrongClock) set(off time.Duration)       { c.off.Store(int64(off)) }
func (c *wrongClock) config(cfg *schedule.Config) { cfg.Clock, cfg.PollInterval = c, time.Second }

// occurrences counts the runs of each intended time.
type occurrences struct {
	mu   sync.Mutex
	runs map[time.Time]int
}

func (o *occurrences) run(_ context.Context, invocation schedule.Invocation) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.runs == nil {
		o.runs = make(map[time.Time]int)
	}
	o.runs[invocation.IntendedAt]++
	return nil
}

// check fails on an occurrence that ran twice and returns the minutes from and
// until, both included, that did not run.
func (o *occurrences) check(t *testing.T, from, until time.Time) (missing []time.Time) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	for at, count := range o.runs {
		if count != 1 {
			t.Error(at, "ran", count, "times")
		}
	}
	for at := from.UTC().Truncate(time.Minute); !at.After(until); at = at.Add(time.Minute) {
		if !at.Before(from) && o.runs[at] == 0 {
			missing = append(missing, at)
		}
	}
	return missing
}

func countMessages(t *testing.T, log *scheduleLog, message string) int {
	t.Helper()
	count := 0
	for _, got := range log.messages(t) {
		if got == message {
			count++
		}
	}
	return count
}

const (
	clockMovedBack = "WARN scheduler clock moved back"
	cursorIsAhead  = "WARN schedule cursor is ahead of the clock"
)

func never() bool { return false }

// withoutCursors hides that backend stores the cursors of catch-up.
func withoutCursors(backend lease.Backend) lease.Backend { return struct{ lease.Backend }{backend} }

// Eight hours ahead for ten minutes: every other occurrence of the day still runs
// at its time, and those that ran early do not run again.
func TestCorrectedClockContinuesWithTheRightTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		_, log, stop := runScheduler(t, newAuthority(t, never), clock.config, every(t, "licences", ran.run))
		time.Sleep(3*time.Minute + 30*time.Second)
		clock.set(8 * time.Hour)
		time.Sleep(10 * time.Minute)
		clock.set(0)
		corrected := time.Now()
		time.Sleep(10 * time.Hour)
		until := time.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, corrected, until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences never ran, first", missing[0])
		}
		if countMessages(t, log, clockMovedBack) != 1 {
			t.Fatal(log.messages(t))
		}
	})
}

// The clock is corrected while the lease backend is away, so nobody leads: the next
// term leaves out only the time that ran early, and says so.
func TestClockCorrectedBetweenTwoTerms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		var outage atomic.Bool
		scheduler, log, stop := runScheduler(t, newAuthority(t, outage.Load), clock.config, every(t, "licences", ran.run))
		time.Sleep(30*time.Minute + 30*time.Second)
		clock.set(8 * time.Hour)
		time.Sleep(2 * time.Minute)
		outage.Store(true)
		time.Sleep(40 * time.Second)
		if scheduler.Snapshot().Leader {
			t.Fatal("the term outlived the outage")
		}
		clock.set(0)
		outage.Store(false)
		corrected := time.Now()
		time.Sleep(10 * time.Hour)
		until := time.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, corrected, until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences never ran, first", missing[0])
		}
		if countMessages(t, log, clockMovedBack) != 1 {
			t.Fatal(log.messages(t))
		}
	})
}

// An occurrence up to Grace old still runs right after a step ahead, so the time that
// is left out later begins before the first wrong reading.
func TestOccurrenceJustBeforeAStepAheadRunsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		daily, err := schedule.DailyAt("report", "08:00", time.UTC, ran.run)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, _, stop := runScheduler(t, newAuthority(t, never), clock.config, daily)
		time.Sleep(30*time.Second + 200*time.Millisecond)
		// The poll after 31 seconds reads half a second past eight.
		clock.set(8*time.Hour + 500*time.Millisecond - 31*time.Second)
		time.Sleep(2 * time.Minute)
		first := start.Add(8 * time.Hour).UTC()
		if ran.check(t, first, first); ran.runs[first] != 1 {
			t.Fatal("the occurrence did not run at the wrong time", ran.runs)
		}
		clock.set(0)
		time.Sleep(33 * time.Hour)
		stop()
		if missing := ran.check(t, first, first); len(missing) != 0 || len(ran.runs) != 2 || ran.runs[first.Add(24*time.Hour)] != 1 {
			t.Fatal("runs", ran.runs)
		}
	})
}

// Each step back leaves a span behind. The clock can return to a time before an
// older one of them.
func TestClockStepsBackSeveralTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		start := time.Now()
		_, _, stop := runScheduler(t, newAuthority(t, never), clock.config, every(t, "licences", ran.run))
		time.Sleep(20*time.Minute + 30*time.Second)
		clock.set(-5 * time.Minute) // 00:15:30, and 00:25:30 before the next step
		time.Sleep(10 * time.Minute)
		clock.set(-8 * time.Minute) // 00:22:30
		time.Sleep(10 * time.Second)
		clock.set(-18 * time.Minute) // 00:12:40
		time.Sleep(time.Hour)
		until := clock.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, start.Add(time.Minute), until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences never ran, first", missing[0])
		}
	})
}

// An occurrence that waits for an execution slot has not had its turn yet when the
// clock goes back, so it keeps its place.
func TestClockThatGoesBackKeepsAWaitingOccurrence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		start := time.Now()
		release := make(chan struct{})
		configure := func(c *schedule.Config) {
			clock.config(c)
			c.Concurrency, c.CapacityWait = 1, 10*time.Minute
		}
		holder := every(t, "holder", func(context.Context, schedule.Invocation) error { <-release; return nil })
		waiting, err := schedule.Every("waiting", 3*time.Minute, ran.run)
		if err != nil {
			t.Fatal(err)
		}
		_, log, stop := runScheduler(t, newAuthority(t, never), configure, holder, waiting)
		time.Sleep(5 * time.Minute)
		clock.set(-90 * time.Second) // 00:03:30
		time.Sleep(10 * time.Second)
		if len(ran.runs) != 0 || countMessages(t, log, clockMovedBack) != 1 {
			t.Fatal("before the slot was free", ran.runs, log.messages(t))
		}
		close(release)
		time.Sleep(10 * time.Minute)
		stop()
		if at := start.Add(3 * time.Minute).UTC(); ran.runs[at] != 1 {
			t.Fatal("the waiting occurrence was lost", ran.runs, log.messages(t))
		}
	})
}

// The time before the election belongs to a process that may have had the same wrong
// clock. This process does not know what ran, so it waits, and says so.
func TestClockThatWasAheadAtTheElectionRepeatsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		clock.set(2 * time.Hour)
		backend := newAuthority(t, never)
		var ran occurrences
		first, _, stopFirst := runScheduler(t, backend, clock.config, every(t, "licences", ran.run))
		time.Sleep(10*time.Minute + 30*time.Second)
		if !first.Snapshot().Leader {
			t.Fatal("no leader")
		}
		stopFirst()
		_, log, stop := runScheduler(t, backend, clock.config, every(t, "licences", ran.run))
		time.Sleep(10 * time.Minute)
		wrong := clock.Now()
		clock.set(0)
		time.Sleep(3 * time.Hour)
		until := time.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, wrong.Add(time.Second), until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences after the wrong time never ran, first", missing[0])
		}
		if countMessages(t, log, clockMovedBack) != 1 {
			t.Fatal(log.messages(t))
		}
	})
}

// A clock that is wrong in the other direction for a moment costs no occurrence
// after its return.
func TestClockThatWasBehindForAMoment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		_, _, stop := runScheduler(t, newAuthority(t, never), clock.config, every(t, "licences", ran.run))
		time.Sleep(10*time.Minute + 30*time.Second)
		clock.set(-8 * time.Hour)
		time.Sleep(10 * time.Minute)
		clock.set(0)
		returned := time.Now()
		time.Sleep(time.Hour)
		until := time.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, returned, until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences never ran, first", missing[0])
		}
	})
}

// A stored cursor is one time and does not tell which occurrences before it ran, so
// a schedule with catch-up waits for it, also in the next process, and says so.
func TestCatchUpWaitsForACursorAheadOfTheClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		options := schedule.DefaultOptions()
		options.CatchUp = schedule.CatchUp{Window: 5 * time.Minute, Max: 5}
		backend := newAuthority(t, never)
		_, first, stop := runScheduler(t, backend, clock.config, every(t, "licences", ran.run, options))
		time.Sleep(3*time.Minute + 30*time.Second)
		clock.set(2 * time.Hour)
		time.Sleep(10 * time.Minute)
		wrong := clock.Now()
		clock.set(0)
		time.Sleep(10 * time.Minute)
		stop()
		_, second, stop := runScheduler(t, backend, clock.config, every(t, "licences", ran.run, options))
		time.Sleep(3 * time.Hour)
		until := time.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, wrong, until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences after the cursor never ran, first", missing[0])
		}
		for _, log := range []*scheduleLog{first, second} {
			if countMessages(t, log, cursorIsAhead) != 1 {
				t.Fatal(log.messages(t))
			}
		}
	})
}

// The position is also ahead of the clock when no backend stores it, and while the
// run that reached it is still active.
func TestCatchUpThatWaitsWithoutAStoredCursorIsNamed(t *testing.T) {
	for name, betweenTerms := range map[string]bool{"next term": true, "active run": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var clock wrongClock
				var outage atomic.Bool
				options := schedule.DefaultOptions()
				options.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 1}
				work := func(context.Context, schedule.Invocation) error { return nil }
				if !betweenTerms {
					work = func(ctx context.Context, _ schedule.Invocation) error {
						if clock.off.Load() != 0 {
							<-ctx.Done()
						}
						return ctx.Err()
					}
				}
				scheduler, log, stop := runScheduler(t, withoutCursors(newAuthority(t, outage.Load)), clock.config, every(t, "licences", work, options))
				time.Sleep(3*time.Minute + 30*time.Second)
				clock.set(8 * time.Hour)
				time.Sleep(2 * time.Minute)
				if betweenTerms {
					outage.Store(true)
					time.Sleep(40 * time.Second)
					outage.Store(false)
				}
				clock.set(0)
				time.Sleep(2 * time.Second)
				if next := scheduler.Snapshot().Schedules[0].Next; time.Until(next) < 7*time.Hour {
					t.Fatal("the schedule does not wait", next)
				}
				stop()
				if countMessages(t, log, cursorIsAhead) != 1 {
					t.Fatal(log.messages(t))
				}
			})
		})
	}
}

// The clock runs over the time of a daily schedule by more than its window, so nothing
// ran there. Its cursor is not ahead of the corrected clock and the schedule does not
// wait. Without a stored cursor a process that did not lead at the right time before
// cannot know that.
func TestCatchUpRunsAnOccurrenceThatAWrongClockJumpedOver(t *testing.T) {
	for name, test := range map[string]struct {
		ahead, stored bool
		jump          time.Duration // time of day 20 minutes before the correction
		runs          int
	}{
		"in a term":                                 {stored: true, jump: time.Hour, runs: 1},
		"in a term, no stored cursor":               {jump: time.Hour, runs: 1},
		"the right time passes, no stored cursor":   {jump: 8*time.Hour + 50*time.Minute, runs: 1},
		"already at the election":                   {ahead: true, stored: true, jump: time.Hour, runs: 1},
		"already ahead, the right time passes":      {ahead: true, stored: true, jump: 8*time.Hour + 50*time.Minute, runs: 1},
		"already at the election, no stored cursor": {ahead: true, jump: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var clock wrongClock
				var ran occurrences
				options := schedule.DefaultOptions()
				options.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 1}
				daily, err := schedule.DailyAt("report", "09:00", time.UTC, ran.run)
				if err == nil {
					daily, err = daily.With(options)
				}
				if err != nil {
					t.Fatal(err)
				}
				var backend lease.Backend = newAuthority(t, never)
				if !test.stored {
					backend = withoutCursors(backend)
				}
				// An earlier process runs the occurrence of the day before.
				midnight := time.Now().Add(24 * time.Hour)
				_, _, stop := runScheduler(t, backend, clock.config, daily)
				time.Sleep(10 * time.Hour)
				stop()
				time.Sleep(time.Until(midnight))
				if test.ahead {
					clock.set(12 * time.Hour)
				}
				_, log, stop := runScheduler(t, backend, clock.config, daily)
				time.Sleep(test.jump)
				clock.set(12 * time.Hour)
				time.Sleep(20 * time.Minute)
				clock.set(0)
				time.Sleep(20 * time.Hour)
				stop()
				nine := midnight.Add(9 * time.Hour).UTC()
				if ran.check(t, nine, nine); ran.runs[nine] != test.runs || countMessages(t, log, clockMovedBack) != 1 || countMessages(t, log, cursorIsAhead) != 0 {
					t.Fatal("runs", ran.runs, log.messages(t))
				}
			})
		})
	}
}

// Maintenance holds the occurrences before and during the wrong time. This process knows
// that they did not run, with and without a stored cursor, and makes up for them.
func TestCatchUpRunsWhatMaintenanceHeldWhileTheClockWasWrong(t *testing.T) {
	for name, stored := range map[string]bool{"stored cursor": true, "no stored cursor": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var clock wrongClock
				var ran occurrences
				var gate maintenance.Gate
				options := schedule.DefaultOptions()
				options.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 60}
				options.WithoutOverlap = false
				var backend lease.Backend = newAuthority(t, never)
				first := time.Now().Add(time.Minute)
				if stored {
					_, _, stop := runScheduler(t, backend, clock.config, every(t, "licences", ran.run, options))
					time.Sleep(5*time.Minute + 30*time.Second)
					stop()
				} else {
					backend = withoutCursors(backend)
				}
				_, log, stop := runSchedulerIn(t, maintenance.WithContext(context.Background(), &gate), backend, clock.config, every(t, "licences", ran.run, options))
				time.Sleep(5*time.Minute + 30*time.Second)
				for _, step := range []struct {
					closed bool
					off    time.Duration
				}{{closed: true}, {closed: true, off: 8 * time.Hour}, {closed: true}, {}} {
					if err := gate.Set(step.closed); err != nil {
						t.Fatal(err)
					}
					clock.set(step.off)
					time.Sleep(2 * time.Minute)
				}
				time.Sleep(10 * time.Hour)
				until := time.Now().Add(-time.Minute)
				stop()
				if missing := ran.check(t, first, until); len(missing) != 0 {
					t.Fatal(len(missing), "occurrences never ran:", missing)
				}
				if countMessages(t, log, clockMovedBack) != 1 {
					t.Fatal(log.messages(t))
				}
			})
		})
	}
}

// unreadableCursors stores cursors that nobody can read back.
type unreadableCursors struct{ authority }

func (unreadableCursors) ScheduleCursor(context.Context, lease.Key) (time.Time, bool, error) {
	return time.Time{}, false, errors.New("LOADING")
}

// The cursor of a weekly schedule expires long before its next occurrence. A process
// that finds none, or cannot read it, does not know that an earlier one ran Monday
// 09:00, so a corrected clock must not bring that occurrence back.
func TestCatchUpWithoutAStoredCursorRepeatsNothing(t *testing.T) {
	monday := time.Date(2000, 1, 3, 9, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		deploy       time.Duration // from the first run to the next process, longer than the window
		unreadable   bool
		corrected    time.Duration // from the first run to the corrected time
		betweenTerms bool
	}{
		"cursor expired":                          {deploy: 26 * time.Hour, corrected: -30 * time.Hour},
		"cursor not readable":                     {deploy: 2 * time.Hour, unreadable: true, corrected: -30 * time.Hour},
		"back into the window":                    {deploy: 26 * time.Hour, corrected: 10 * time.Minute},
		"back into the window, between two terms": {deploy: 26 * time.Hour, corrected: 10 * time.Minute, betweenTerms: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var clock wrongClock
				var ran occurrences
				var outage atomic.Bool
				options := schedule.DefaultOptions()
				options.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 1}
				weekly, err := schedule.Cron("report", "0 0 9 * * MON", time.UTC, ran.run)
				if err == nil {
					weekly, err = weekly.With(options)
				}
				if err != nil {
					t.Fatal(err)
				}
				store := newAuthority(t, outage.Load)
				clock.set(time.Until(monday.Add(-time.Hour)))
				configure := func(c *schedule.Config) { c.Clock, c.PollInterval = &clock, 10*time.Second }
				_, _, stop := runScheduler(t, store, configure, weekly)
				time.Sleep(time.Hour + test.deploy)
				stop()
				if ran.runs[monday] != 1 {
					t.Fatal("the first process did not run it", ran.runs)
				}
				var backend lease.Backend = store
				if test.unreadable {
					backend = unreadableCursors{store}
				}
				scheduler, log, stop := runScheduler(t, backend, configure, weekly)
				time.Sleep(10 * time.Minute)
				if test.betweenTerms {
					outage.Store(true)
					time.Sleep(40 * time.Second)
					if scheduler.Snapshot().Leader {
						t.Fatal("the term outlived the outage")
					}
				}
				clock.set(time.Until(monday.Add(test.corrected)))
				outage.Store(false)
				time.Sleep(9 * 24 * time.Hour)
				stop()
				if ran.check(t, monday, monday); ran.runs[monday.Add(7*24*time.Hour)] != 1 || countMessages(t, log, clockMovedBack) != 1 {
					t.Fatal("runs", ran.runs, log.messages(t))
				}
			})
		})
	}
}

// A step back of less than a minute is an ordinary adjustment: the time stands still
// until the clock has caught up, and nothing is reported.
func TestSmallStepBackIsNoCorrection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var clock wrongClock
		var ran occurrences
		start := time.Now()
		scheduler, log, stop := runScheduler(t, newAuthority(t, never), clock.config, every(t, "licences", ran.run))
		time.Sleep(3*time.Minute + 30*time.Second)
		clock.set(-59 * time.Second)
		time.Sleep(10 * time.Second)
		if next := scheduler.Snapshot().Schedules[0].Next; !next.Equal(start.Add(4 * time.Minute)) {
			t.Fatal("next", next)
		}
		time.Sleep(10 * time.Minute)
		until := clock.Now().Add(-time.Minute)
		stop()
		if missing := ran.check(t, start.Add(time.Minute), until); len(missing) != 0 {
			t.Fatal(len(missing), "occurrences never ran, first", missing[0])
		}
		if countMessages(t, log, clockMovedBack) != 0 {
			t.Fatal(log.messages(t))
		}
	})
}

// While the time ahead of a corrected clock is left out, Snapshot names the first
// occurrence after it and not one that will not run.
func TestSnapshotNamesTheNextRunAfterACorrection(t *testing.T) {
	for name, ahead := range map[string]bool{"in a term": false, "already at the election": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var clock wrongClock
				var ran occurrences
				if ahead {
					clock.set(20 * time.Minute)
				}
				scheduler, _, stop := runScheduler(t, newAuthority(t, never), clock.config, every(t, "licences", ran.run))
				time.Sleep(3*time.Minute + 30*time.Second)
				clock.set(20 * time.Minute)
				time.Sleep(10 * time.Minute)
				clock.set(0)
				var named []time.Time
				for range 60 {
					time.Sleep(30 * time.Second)
					named = append(named, scheduler.Snapshot().Schedules[0].Next)
				}
				time.Sleep(time.Hour)
				stop()
				ran.check(t, time.Time{}, time.Time{})
				for _, next := range named {
					if ran.runs[next] != 1 {
						t.Fatal("named", next, "which never ran")
					}
				}
			})
		})
	}
}

// Whatever the clock does, one process never runs an occurrence twice.
func TestClockStepsNeverRepeatAnOccurrence(t *testing.T) {
	for seed := range uint64(40) {
		synctest.Test(t, func(t *testing.T) {
			random := rand.New(rand.NewPCG(seed, 1))
			var clock wrongClock
			options := schedule.DefaultOptions()
			options.CatchUp = schedule.CatchUp{Window: 5 * time.Minute, Max: 5}
			var plain, replayed occurrences
			var outage atomic.Bool
			var gate maintenance.Gate
			var backend lease.Backend = newAuthority(t, outage.Load)
			if seed%2 == 1 {
				backend = withoutCursors(backend)
			}
			_, _, stop := runSchedulerIn(t, maintenance.WithContext(context.Background(), &gate), backend, clock.config, every(t, "plain", plain.run), every(t, "replayed", replayed.run, options))
			var steps []time.Duration
			for range 12 {
				off := time.Duration(random.Int64N(int64(4*time.Hour))) - 2*time.Hour
				if random.IntN(3) == 0 {
					off /= 60
				}
				steps = append(steps, off)
				// Some steps fall between two terms, and some are followed by the end of one.
				moment := random.IntN(4)
				if moment == 0 {
					outage.Store(true)
					time.Sleep(40 * time.Second)
				}
				// Maintenance begins or ends at some of them.
				if random.IntN(3) == 0 {
					if err := gate.Set(gate.Admit() == nil); err != nil {
						t.Fatal(err)
					}
				}
				clock.set(off)
				outage.Store(moment == 1)
				time.Sleep(time.Duration(random.Int64N(int64(40 * time.Minute))))
				outage.Store(false)
				time.Sleep(time.Duration(random.Int64N(int64(20 * time.Minute))))
			}
			stop()
			if plain.check(t, time.Time{}, time.Time{}); t.Failed() {
				t.Fatal("seed", seed, "steps", steps)
			}
			if replayed.check(t, time.Time{}, time.Time{}); t.Failed() {
				t.Fatal("seed", seed, "steps with catch-up", steps)
			}
			if len(plain.runs) == 0 || slices.Max(steps) == 0 {
				t.Fatal("nothing ran")
			}
		})
	}
}
