package schedule

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/observability"
)

var leadershipFamily = lease.Define[Group]("foundry.schedule.leadership", keyspace.StringKeys[Group]())

type overlapKey struct {
	group    Group
	schedule ID
}

var overlapFamily = lease.Define("foundry.schedule.overlap", keyspace.NewCodec(func(k overlapKey) (string, error) {
	// Semantic group/schedule IDs cannot contain the separator.
	return string(k.group) + ":" + string(k.schedule), nil
}))

// Scheduler borrows the shared lease manager. Run is single-use. Cancelling
// Run's context, or Drain, stops admission and lets running tasks finish within
// DrainTimeout while leadership is kept; a catch-up run still waiting for its
// overlap lease is cancelled at once. Stop cancels tasks immediately. Done
// waits for their actual exit. Keep the manager/backend alive until Done;
// Module supplies foundation dependency order. A Scheduler must not be copied.
type Scheduler struct {
	config                                      Config
	registry                                    *Registry
	namespace                                   keyspace.Namespace
	leadership                                  lease.Leases[Group]
	overlaps                                    lease.Leases[overlapKey]
	cursors                                     CursorBackend
	leasePoll                                   time.Duration
	logger                                      *slog.Logger
	mu                                          sync.Mutex
	started, running, stopped, draining, leader bool
	cancel, stopAdmission                       context.CancelFunc
	drainTimer                                  *time.Timer
	done                                        chan struct{}
	active                                      int
	status                                      []ScheduleStatus
	progress                                    []progress
	history                                     []Record
	lastTime                                    time.Time
	cursor                                      int
	acquisitions, losses, coordinationFailures  uint64
	troubled                                    time.Time // last record of reportElection without a restored one after it
	passage                                     passage
	tasks                                       sync.WaitGroup
}

// New validates settings and binds coordination declarations to the borrowed lease manager.
// It constructs the scheduler without starting execution.
func New(manager *lease.Manager, registry *Registry, config Config) (*Scheduler, error) {
	if manager == nil || registry == nil || len(registry.entries) == 0 {
		return nil, safeerror.NewFault(fault.Invalid, "scheduler requires leases and registered schedules")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := manager.ValidateScope(config.LeadershipTTL, 0); err != nil {
		return nil, err
	}
	for _, d := range registry.entries {
		if err := manager.ValidateScope(d.options.OverlapTTL, 0); err != nil {
			return nil, err
		}
	}
	leader, err := leadershipFamily.Bind(manager)
	if err != nil {
		return nil, err
	}
	overlaps, err := overlapFamily.Bind(manager)
	if err != nil {
		return nil, err
	}
	s := &Scheduler{config: config, registry: registry, namespace: manager.Namespace(), leadership: leader, overlaps: overlaps, leasePoll: manager.PollInterval(), logger: config.Logger, done: make(chan struct{})}
	if cursors, ok := manager.BorrowedBackend().(CursorBackend); ok {
		s.cursors = cursors
	}
	for _, d := range registry.entries {
		enabled := len(d.options.Environments) == 0 || slices.Contains(d.options.Environments, s.namespace.Environment)
		s.status = append(s.status, ScheduleStatus{ID: d.id, Enabled: enabled})
	}
	s.progress = make([]progress, len(s.status))
	return s, nil
}

// bindLogger supplies the application logger before Run when Config.Logger is nil.
func (s *Scheduler) bindLogger(logger *slog.Logger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logger == nil && !s.started {
		s.logger = logger
	}
}

// Run drops caller context values except the observability recorder and the
// maintenance gate; cancellation is inherited. Tasks receive explicit system
// attribution. Losing leadership cancels that epoch's tasks and is logged; the
// election is retried after a bounded polling interval, never executing unfenced.
// Parent cancellation starts a graceful drain.
func (s *Scheduler) Run(ctx context.Context) error {
	if s == nil || s.done == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "scheduler requires initialization and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return safeerror.NewFault(fault.Closed, "scheduler already started or stopped")
	}
	run, cancel := context.WithCancel(context.Background())
	run = maintenance.WithContext(observability.WithContext(run, observability.FromContext(ctx)), admissionGate(ctx))
	admit, stopAdmission := context.WithCancel(run)
	s.started = true
	s.running = true
	s.cancel = cancel
	s.stopAdmission = stopAdmission
	s.mu.Unlock()
	stopParent := context.AfterFunc(ctx, s.drain)
	defer stopParent()
	var result error
	for admit.Err() == nil {
		var fatal error
		led, err := s.leadership.WithProof(run, s.config.Group, s.config.LeadershipTTL, 0, func(leader context.Context, proof lease.Proof) error {
			fatal = s.epoch(leader, admit, proof)
			if errorgraph.Is(fatal, context.Canceled) || errorgraph.Is(fatal, lease.ErrLost) {
				fatal = nil
			}
			if fatal != nil {
				s.stop()
			}
			return fatal
		})
		if fatal != nil {
			result = fatal
			break
		}
		if admit.Err() != nil {
			break
		}
		if err != nil {
			s.mu.Lock()
			s.coordinationFailures++
			s.mu.Unlock()
		}
		s.reportElection(run, led, err)
		timer := time.NewTimer(s.config.PollInterval)
		select {
		case <-admit.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	s.stop()
	s.tasks.Wait()
	cancel()
	s.mu.Lock()
	if s.drainTimer != nil {
		s.drainTimer.Stop()
	}
	s.running = false
	s.leader = false
	close(s.done)
	s.mu.Unlock()
	return result
}

// admissionGate prefers the application's carried maintenance gate and falls
// back to the observation recorder's gate for standalone recorder contexts.
func admissionGate(ctx context.Context) *maintenance.Gate {
	if gate := maintenance.FromContext(ctx); gate != nil {
		return gate
	}
	return observability.FromContext(ctx).Gate()
}

// readClock holds the time still while the clock is less than clockStep behind an
// earlier reading. A clock further behind was wrong before and is followed back.
func (s *Scheduler) readClock() (time.Time, error) {
	var now time.Time
	err := callback.Isolated("scheduler clock", func() error { now = s.config.Clock.Now().UTC(); return nil })
	if err != nil {
		return time.Time{}, err
	}
	if !validInstant(now) {
		return time.Time{}, safeerror.NewFault(fault.Invalid, "scheduler clock is outside the supported range")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if back := s.lastTime.Sub(now); back > 0 && back < clockStep {
		now = s.lastTime
	}
	s.lastTime = now
	return now, nil
}
func catchUpStart(now time.Time, window time.Duration) time.Time {
	start := now.Add(-window)
	epoch := time.Unix(0, 0).UTC()
	if !start.After(epoch) {
		return epoch
	}
	return start.Add(-time.Nanosecond)
}
func (s *Scheduler) epoch(ctx, admit context.Context, proof lease.Proof) error {
	// Persisted cursors resume catch-up after the last handled occurrence, so a
	// restart or leadership change does not replay completed work.
	cursors := s.loadCursors(ctx)
	if admit.Err() != nil {
		return s.drainTasks(ctx)
	}
	now, err := s.readClock()
	if err != nil {
		return err
	}
	s.mu.Lock()
	back := s.passage.begin(now, s.config.Grace)
	for i := range s.status {
		s.progress[i].reached, s.progress[i].stored = cursors[i]
		if err := s.resume(i, now, back != 0); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	s.leader = true
	s.acquisitions++
	s.mu.Unlock()
	s.reportLeading(ctx)
	s.reportClock(ctx, back)
	s.reportCursors(ctx, now)
	defer func() {
		s.mu.Lock()
		s.leader = false
		if !s.stopped && ctx.Err() != nil {
			s.losses++
		}
		s.mu.Unlock()
	}()
	var ticks <-chan time.Time
	if s.config.Wake == nil {
		ticker := time.NewTicker(s.config.PollInterval)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		if err := proof.Validate(); err != nil {
			return err
		}
		skipped, handled, err := s.tick(ctx, admit, proof, now)
		s.reportSkipped(ctx, skipped)
		for _, item := range handled {
			s.advanceCursor(item.index, item.at)
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-admit.Done():
			return s.drainTasks(ctx)
		case _, ok := <-s.config.Wake:
			if !ok {
				return safeerror.NewFault(fault.Closed, "scheduler wake channel closed")
			}
		case <-ticks:
		}
		now, err = s.readClock()
		if err != nil {
			return err
		}
		if err := s.followClock(ctx, now); err != nil {
			return err
		}
	}
}

// followClock moves the term to now. When the clock was corrected back, each
// schedule continues with its next occurrence from now on.
func (s *Scheduler) followClock(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	back := s.passage.advance(now, s.config.Grace)
	if back == 0 {
		s.mu.Unlock()
		return nil
	}
	for i := range s.status {
		status, pending := &s.status[i], &s.progress[i]
		if !status.Next.IsZero() && !status.Next.After(now) {
			// It is still due and waits for its execution slot from now on.
			if !pending.deferred.IsZero() {
				pending.deferred = now
			}
			continue
		}
		if err := s.resume(i, now, true); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	s.mu.Unlock()
	s.reportClock(ctx, back)
	s.reportCursors(ctx, now)
	return nil
}

// resume finds the next occurrence of an enabled schedule from now on or, with
// catch-up, after its cursor and inside its window. Without a stored cursor nothing
// tells what ran before this term, and a corrected clock can return to that time. The
// window then reaches back only to the start of the term.
func (s *Scheduler) resume(index int, now time.Time, corrected bool) error {
	status, pending, d := &s.status[index], &s.progress[index], s.registry.entries[index]
	if !status.Enabled {
		return nil
	}
	after := now
	if d.options.CatchUp.Window != 0 {
		start := catchUpStart(now, d.options.CatchUp.Window)
		if corrected && !pending.stored {
			start = later(start, s.passage.term)
		}
		after = later(start, pending.cursor())
	}
	pending.deferred = time.Time{}
	var err error
	status.Next, err = s.next(index, after)
	return err
}

// next returns the first occurrence after a time, or zero when there is none. It
// leaves out the time that had its turn before the clock was corrected back, unless
// a cursor tells what ran: a stored one, or in a term of this process its own.
func (s *Scheduler) next(index int, after time.Time) (time.Time, error) {
	d := s.registry.entries[index]
	next, err := d.spec.Next(after)
	until := s.passage.to
	if d.options.CatchUp.Window != 0 {
		until = s.passage.unknown
	}
	if err == nil && !s.progress[index].stored && s.passage.passed(next, until) {
		next, err = d.spec.Next(until)
	}
	if callback.ErrorIs(err, fault.Missing) {
		err = nil
	}
	return next, err
}

// drainTasks keeps leadership (and each task's overlap lease) while admitted
// tasks finish. The drain deadline cancels ctx through Stop.
func (s *Scheduler) drainTasks(ctx context.Context) error {
	finished := make(chan struct{})
	go func() { s.tasks.Wait(); close(finished) }()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type cursorAdvance struct {
	index int
	at    time.Time
}

func (s *Scheduler) tick(ctx, admit context.Context, proof lease.Proof, now time.Time) ([]Record, []cursorAdvance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining || s.stopped || admit.Err() != nil {
		return nil, nil, nil
	}
	var skipped []Record
	var handled []cursorAdvance
	budget := s.config.MaxPerTick
	start := s.cursor
	s.cursor = (s.cursor + 1) % len(s.status)
	gate := maintenance.FromContext(ctx)
	for offset := range len(s.status) {
		i := (start + offset) % len(s.status)
		status := &s.status[i]
		pending := &s.progress[i]
		d := s.registry.entries[i]
		if !status.Enabled || status.Next.IsZero() || status.Next.After(now) {
			continue
		}
		catchUp := d.options.CatchUp.Window != 0
		due := []time.Time{status.Next}
		if catchUp {
			first := status.Next
			if first.Before(now.Add(-d.options.CatchUp.Window)) {
				first, _ = d.spec.Next(catchUpStart(now, d.options.CatchUp.Window))
			}
			recent, oldest, dropped, err := recentOccurrences(d, first, now, max(1, d.options.CatchUp.Max))
			if err != nil {
				return skipped, handled, err
			}
			if dropped > 0 {
				record := Record{Invocation: occurrence(s.namespace, s.config.Group, d.id, oldest), State: Skipped, Reason: BacklogLimited, FinishedAt: now}
				s.record(record)
				skipped = append(skipped, record)
			}
			due = recent
			if len(due) == 0 {
				if d.options.EvenInMaintenanceMode || gate.Admit() == nil {
					pending.deferred = time.Time{}
					status.Next, _ = s.next(i, now)
				}
				continue
			}
		}
	occurrences:
		for index, intended := range due {
			if admit.Err() != nil {
				return skipped, handled, nil
			}
			if budget == 0 {
				status.Next = intended
				return skipped, handled, nil
			}
			// Leave Next unchanged while paused. Resume uses the declaration's
			// existing catch-up window/budget instead of creating an unbounded burst.
			// A capacity wait ends here, so resume applies Grace again.
			if !d.options.EvenInMaintenanceMode && gate.Admit() != nil {
				status.Next = intended
				pending.deferred = time.Time{}
				break occurrences
			}
			if err := proof.Validate(); err != nil {
				return skipped, handled, err
			}
			if err := ctx.Err(); err != nil {
				return skipped, handled, err
			}
			if !catchUp && !d.options.admits(d.spec, intended) {
				// A filtered occurrence behaves like a time the spec never
				// produced: no history, no log and no execution slot.
				pending.deferred = time.Time{}
				next, err := s.next(i, now)
				if err != nil {
					return skipped, handled, err
				}
				status.Next = next
				break occurrences
			}
			invocation := occurrence(s.namespace, s.config.Group, d.id, intended)
			reason := NoReason
			last := intended
			switch {
			case !catchUp && pending.deferred.IsZero() && intended.Before(now.Add(-s.config.Grace)):
				reason = Missed
			case s.active >= s.config.Concurrency:
				// Wait briefly for a slot before skipping the occurrence.
				if pending.deferred.IsZero() {
					pending.deferred = now
				}
				if now.Sub(pending.deferred) < s.config.CapacityWait {
					status.Next = intended
					break occurrences
				}
				reason = CapacityReached
				last = due[len(due)-1]
			// A run that an earlier leadership epoch cancelled does not skip a
			// catch-up occurrence here: awaitOverlap waits a bounded time for that
			// run's overlap lease.
			case d.options.WithoutOverlap && status.Active != 0 && (!catchUp || pending.admitted == s.acquisitions):
				reason = OverlapBusy
			}
			pending.deferred = time.Time{}
			pending.reached = last
			budget--
			if reason != NoReason {
				record := Record{Invocation: invocation, State: Skipped, Reason: reason, FinishedAt: now}
				s.record(record)
				skipped = append(skipped, record)
				if catchUp {
					handled = append(handled, cursorAdvance{i, last})
				}
			} else {
				id, err := model.NewIDAt[Execution](time.Now())
				if err != nil {
					return skipped, handled, err
				}
				s.active++
				status.Active++
				pending.admitted = s.acquisitions
				s.record(Record{Execution: id, Invocation: invocation, State: Running, StartedAt: now})
				s.tasks.Go(func() { s.execute(ctx, admit, i, id, invocation, now) })
			}
			cursor := last
			if !catchUp || last == due[len(due)-1] {
				cursor = now
			}
			next, err := s.next(i, cursor)
			if err != nil {
				return skipped, handled, err
			}
			status.Next = next
			if !catchUp || last != intended || index == len(due)-1 {
				break occurrences
			}
		}
	}
	return skipped, handled, nil
}

// recentScanLimit bounds forward enumeration before searching for the tail.
const recentScanLimit = 10000

// recentOccurrences returns at most limit of the most recent occurrences in
// [first, now], oldest first. dropped counts older occurrences that were not
// selected (a lower bound when the span had to be narrowed); oldest is the
// earliest of them.
func recentOccurrences(d Declaration, first, now time.Time, limit int) ([]time.Time, time.Time, int, error) {
	nextDue := func(after time.Time) (time.Time, error) { return d.nextCatchUp(after, now) }
	if !first.IsZero() && !first.After(now) && !d.options.admits(d.spec, first) {
		var err error
		first, err = nextDue(first)
		if err != nil && !callback.ErrorIs(err, fault.Missing) {
			return nil, time.Time{}, 0, err
		}
	}
	var recent []time.Time
	for at, scanned := first, 0; !at.IsZero() && !at.After(now); scanned++ {
		if scanned == recentScanLimit {
			// There are already more than limit occurrences. Fill the tail
			// backwards with the last occurrence at or before each cutoff.
			for i := len(recent) - 1; i >= 0; i-- {
				latest, err := lastOccurrence(nextDue, first, now)
				if err != nil {
					return nil, time.Time{}, 0, err
				}
				recent[i], now = latest, latest.Add(-time.Nanosecond)
			}
			return recent, first, scanned - limit, nil
		}
		if len(recent) == limit {
			recent = recent[1:]
		}
		recent = append(recent, at)
		next, err := nextDue(at)
		if err != nil && !callback.ErrorIs(err, fault.Missing) {
			return nil, time.Time{}, 0, err
		}
		if next.IsZero() || next.After(now) {
			return recent, first, scanned + 1 - len(recent), nil
		}
		at = next
	}
	return nil, time.Time{}, 0, nil
}

// Next(mid) is due exactly when mid precedes the last occurrence by cutoff.
// Move the lower bound to a known occurrence so a sparse tail cannot be lost.
func lastOccurrence(nextDue func(time.Time) (time.Time, error), latest, cutoff time.Time) (time.Time, error) {
	for upper := cutoff; latest.Before(upper); {
		middle := latest.Add(upper.Sub(latest) / 2)
		next, err := nextDue(middle)
		if err != nil && !callback.ErrorIs(err, fault.Missing) {
			return time.Time{}, err
		}
		if next.IsZero() || next.After(cutoff) {
			upper = middle
		} else {
			latest = next
		}
	}
	return latest, nil
}

// drain stops admission and gives running tasks DrainTimeout to finish while
// leadership is kept. The deadline then cancels them like Stop. A catch-up run
// still waiting for its overlap lease is cancelled at once.
func (s *Scheduler) drain() {
	s.mu.Lock()
	if s.stopped || s.draining {
		s.mu.Unlock()
		return
	}
	if !s.running || s.config.DrainTimeout == 0 {
		s.mu.Unlock()
		s.stop()
		return
	}
	s.draining = true
	stopAdmission := s.stopAdmission
	s.drainTimer = time.AfterFunc(s.config.DrainTimeout, s.stop)
	s.mu.Unlock()
	stopAdmission()
}
func (s *Scheduler) stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	cancel, stopAdmission := s.cancel, s.stopAdmission
	if !s.running {
		close(s.done)
	}
	s.mu.Unlock()
	if stopAdmission != nil {
		stopAdmission()
	}
	if cancel != nil {
		cancel()
	}
}

// Stop cancels running tasks immediately and bounds only the caller's wait.
func (s *Scheduler) Stop(ctx context.Context) error {
	return s.shutdown(ctx, s.stop)
}

// Drain stops admission and lets running tasks finish within DrainTimeout
// before cancelling them; a catch-up run still waiting for its overlap lease is
// cancelled at once. ctx bounds only the caller's wait.
func (s *Scheduler) Drain(ctx context.Context) error {
	return s.shutdown(ctx, s.drain)
}

func (s *Scheduler) shutdown(ctx context.Context, begin func()) error {
	if s == nil || s.done == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "scheduler stop requires initialization and context")
	}
	frame, _ := ctx.Value(invocationKey{}).(*invocationFrame)
	if frame != nil && frame.scheduler == s && frame.active.Load() {
		return safeerror.NewFault(fault.Cycle, "schedule cannot wait for its own scheduler shutdown")
	}
	begin()
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Done closes after scheduler shutdown waits for actual task exit. A nil scheduler returns nil.
func (s *Scheduler) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.done
}
