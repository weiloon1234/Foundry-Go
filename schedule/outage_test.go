package schedule_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/lease/memory"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// authority is a shared coordination store whose commands fail while down.
type authority struct {
	*cursorBackend
	down func() bool
}

func (b authority) LeaseAcquire(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	if b.down() {
		return false, errors.New("NOPERM")
	}
	return b.Backend.LeaseAcquire(ctx, key, owner, ttl)
}
func (b authority) LeaseRenew(ctx context.Context, key lease.Key, owner lease.Owner, ttl time.Duration) (bool, error) {
	if b.down() {
		return false, errors.New("NOPERM")
	}
	return b.Backend.LeaseRenew(ctx, key, owner, ttl)
}
func (b authority) LeaseRelease(ctx context.Context, key lease.Key, owner lease.Owner) (bool, error) {
	if b.down() {
		return false, errors.New("NOPERM")
	}
	return b.Backend.LeaseRelease(ctx, key, owner)
}

func newAuthority(t *testing.T, down func() bool) authority {
	t.Helper()
	store, err := memory.New(128)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return authority{newCursorBackend(store), down}
}

// outageBetween reports a time from since the call to until after it.
func outageBetween(from, until time.Duration) func() bool {
	start := time.Now()
	return func() bool { at := time.Since(start); return at >= from && at < until }
}

type logRecord struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Message  string    `json:"msg"`
	Reason   string    `json:"reason"`
	CatchUp  bool      `json:"catch_up"`
	Schedule string    `json:"schedule"`
}

// scheduleLog collects the records of one scheduler.
type scheduleLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (l *scheduleLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Write(data)
}

func (l *scheduleLog) records(t *testing.T) []logRecord {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var records []logRecord
	for line := range bytes.Lines(l.data.Bytes()) {
		var record logRecord
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func (l *scheduleLog) messages(t *testing.T) []string {
	t.Helper()
	var messages []string
	for _, record := range l.records(t) {
		messages = append(messages, record.Level+" "+record.Message)
	}
	return messages
}

// runScheduler starts one scheduler process on backend. stop ends it at once.
func runScheduler(t *testing.T, backend lease.Backend, configure func(*schedule.Config), declarations ...schedule.Declaration) (scheduler *schedule.Scheduler, log *scheduleLog, stop func()) {
	t.Helper()
	return runSchedulerIn(t, context.Background(), backend, configure, declarations...)
}

func runSchedulerIn(t *testing.T, ctx context.Context, backend lease.Backend, configure func(*schedule.Config), declarations ...schedule.Declaration) (scheduler *schedule.Scheduler, log *scheduleLog, stop func()) {
	t.Helper()
	manager, err := lease.NewManager(backend, lease.DefaultConfig(keyspace.Namespace{Application: "schedule", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	log = &scheduleLog{}
	config := schedule.DefaultConfig("default")
	config.Logger = slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if configure != nil {
		configure(&config)
	}
	registry, err := schedule.NewRegistry(declarations...)
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err = schedule.New(manager, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		if err := scheduler.Stop(context.Background()); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
		_ = manager.Close(context.Background())
	})
	t.Cleanup(stop)
	return scheduler, log, stop
}

// Redis is away for a moment just before a renewal: the leader keeps its term, its
// running task and the next occurrences.
func TestShortOutageEndsNeitherLeadershipNorRunningTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The clock starts on a minute. Renewals are due every ten seconds.
		backend := newAuthority(t, outageBetween(69500*time.Millisecond, 71*time.Second))
		options := schedule.DefaultOptions()
		options.WithoutOverlap = true
		var results []error
		scheduler, log, stop := runScheduler(t, backend, nil, every(t, "devices", func(ctx context.Context, _ schedule.Invocation) error {
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			results = append(results, ctx.Err())
			return ctx.Err()
		}, options))
		time.Sleep(4*time.Minute + 45*time.Second)
		snapshot := scheduler.Snapshot()
		stop()
		if snapshot.LeadershipAcquisitions != 1 || snapshot.LeadershipLosses != 0 || len(log.records(t)) != 0 {
			t.Fatal("the outage ended the term", snapshot.LeadershipAcquisitions, snapshot.LeadershipLosses, log.messages(t))
		}
		if !slices.Equal(results, []error{nil, nil, nil, nil}) {
			t.Fatal("runs", results)
		}
	})
}

// The first problem is logged at once, a lasting one once a minute, and its end
// once. A standby that waits for the leader logs nothing.
func TestCoordinationTroubleIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var outage atomic.Bool
		outage.Store(true)
		backend := newAuthority(t, outage.Load)
		scheduler, log, stop := runScheduler(t, backend, nil, every(t, "devices", func(context.Context, schedule.Invocation) error { return nil }))
		_, standby, stopStandby := runScheduler(t, standbyAuthority{newAuthority(t, never)}, nil, every(t, "devices", func(context.Context, schedule.Invocation) error { return nil }))
		time.Sleep(150*time.Second + 50*time.Millisecond)
		outage.Store(false)
		time.Sleep(2 * time.Minute)
		if !scheduler.Snapshot().Leader {
			t.Fatal("the scheduler did not lead after the outage")
		}
		want := []string{"ERROR scheduler coordination failed", "ERROR scheduler coordination failed", "ERROR scheduler coordination failed", "INFO scheduler leadership restored"}
		if got := log.messages(t); !slices.Equal(got, want) {
			t.Fatal("refused elections", got)
		}
		records := log.records(t)
		if first, restored := records[0].Time.Sub(start), records[3].Time.Sub(start); first != 0 || restored < 150*time.Second || restored > 151*time.Second {
			t.Fatal("record times", first, restored)
		}

		// A lost term is one record, and the refused elections after it wait for the reminder.
		lost := time.Now()
		outage.Store(true)
		time.Sleep(100 * time.Second)
		outage.Store(false)
		time.Sleep(time.Minute)
		want = append(want, "ERROR scheduler leadership lost", "ERROR scheduler coordination failed", "INFO scheduler leadership restored")
		if got := log.messages(t); !slices.Equal(got, want) {
			t.Fatal("lost leadership", got)
		}
		if at := log.records(t)[4].Time.Sub(lost); at < 19*time.Second || at > 30*time.Second {
			t.Fatal("leadership ended after", at)
		}
		stop()
		stopStandby()
		if got := log.messages(t); !slices.Equal(got, want) {
			t.Fatal("an ordinary stop was logged", got)
		}
		if got := standby.messages(t); len(got) != 0 {
			t.Fatal("an ordinary standby was logged", got)
		}
	})
}

// standbyAuthority finds the lease held whenever its backend answers.
type standbyAuthority struct{ authority }

func (b standbyAuthority) LeaseAcquire(context.Context, lease.Key, lease.Owner, time.Duration) (bool, error) {
	if b.down() {
		return false, errors.New("LOADING")
	}
	return false, nil
}

// A backend that fails now and then beside a leader is one lasting problem, although
// the elections between the failures find that leader.
func TestStandbyWithAFailingBackendDoesNotFloodTheLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		down := func() bool { attempts++; return attempts%10 == 0 }
		_, log, stop := runScheduler(t, standbyAuthority{newAuthority(t, down)}, nil, every(t, "devices", func(context.Context, schedule.Invocation) error { return nil }))
		time.Sleep(10*time.Minute - time.Second)
		stop()
		if got := log.messages(t); len(got) != 10 || countMessages(t, log, "ERROR scheduler coordination failed") != 10 {
			t.Fatal(len(got), "records after", attempts, "elections, first", got[:min(len(got), 3)])
		}
	})
}

// A run that a stop or a lost term cancels does not come back without catch-up, so
// the log is the only place that tells it.
func TestCancelledRunIsLogged(t *testing.T) {
	for _, reason := range []string{"stopped", "leadership_lost"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				down := never
				if reason == "leadership_lost" {
					down = outageBetween(61*time.Second, time.Hour)
				}
				replayed := schedule.DefaultOptions()
				replayed.CatchUp = schedule.CatchUp{Window: time.Hour, Max: 1}
				wait := func(ctx context.Context, _ schedule.Invocation) error { <-ctx.Done(); return ctx.Err() }
				start := time.Now()
				_, log, stop := runScheduler(t, newAuthority(t, down), nil, every(t, "prune", wait), every(t, "licences", wait, replayed))
				time.Sleep(time.Minute + time.Second)
				if reason == "stopped" {
					stop()
				} else {
					time.Sleep(30 * time.Second)
				}
				cancelled := make(map[string]bool)
				for _, record := range log.records(t) {
					if record.Message == "schedule invocation cancelled" && record.Level == "WARN" && record.Reason == reason && record.Time.Sub(start) < 2*time.Minute {
						cancelled[record.Schedule] = record.CatchUp
					}
				}
				if catchUp, found := cancelled["prune"]; !found || catchUp || !cancelled["licences"] {
					t.Fatal(cancelled, log.messages(t))
				}
			})
		})
	}
}

// Leadership outlives the outage, so an occurrence due in it meets a backend that
// cannot give its overlap lease. Catch-up must not count it as handled.
func TestCatchUpWaitsForAnOverlapLeaseThroughAnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		down := outageBetween(59*time.Second, 66*time.Second)
		// Renewals are due five seconds after a full ten, so none meets the occurrence.
		time.Sleep(5 * time.Second)
		options := schedule.DefaultOptions()
		options.WithoutOverlap, options.CatchUp = true, schedule.CatchUp{Window: 5 * time.Minute, Max: 5}
		var ran []time.Duration
		_, log, stop := runScheduler(t, newAuthority(t, down), nil,
			every(t, "devices", func(_ context.Context, invocation schedule.Invocation) error {
				ran = append(ran, invocation.IntendedAt.Sub(start))
				return nil
			}, options))
		time.Sleep(2*time.Minute + 25*time.Second)
		stop()
		// The window before the start is due as well; only the time after it counts here.
		ran = slices.DeleteFunc(ran, func(at time.Duration) bool { return at <= 0 })
		if !slices.Equal(ran, []time.Duration{time.Minute, 2 * time.Minute}) {
			t.Fatal("runs", ran, log.messages(t))
		}
	})
}
