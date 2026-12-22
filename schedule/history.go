package schedule

import (
	"slices"
	"time"
)

// State classifies a schedule execution or skipped occurrence.
type State string

const (
	// Running marks an admitted run whose callbacks have not finished.
	Running State = "running"
	// Succeeded marks a run whose handler and hooks returned without error before its context ended.
	Succeeded State = "succeeded"
	// Failed marks a run that ended with an error, panic, timeout, lost overlap lease or coordination failure;
	// Record.Reason says which.
	Failed State = "failed"
	// Cancelled marks a run whose context was cancelled before it finished, for example by Scheduler.Stop, or
	// whose catch-up wait for the overlap lease a stop, drain or leadership loss ended.
	Cancelled State = "cancelled"
	// Skipped marks an occurrence whose handler was not run; Record.Reason says why.
	Skipped State = "skipped"
)

// Reason classifies an execution outcome without retaining arbitrary callback errors.
type Reason string

const (
	// NoReason accompanies a run that is Running or Succeeded.
	NoReason Reason = ""
	// HandlerFailed reports that the handler returned an error.
	HandlerFailed Reason = "handler_failed"
	// HookFailed reports that the When predicate or the Before or After hook returned an error.
	HookFailed Reason = "hook_failed"
	// Panicked reports that the handler or a hook panicked or called runtime.Goexit.
	Panicked Reason = "panicked"
	// TimedOut reports that the run reached Options.Timeout or, under RunNow, an earlier deadline of the caller.
	TimedOut Reason = "timed_out"
	// Stopped reports a Cancelled run: the scheduler stopped (including at the drain deadline), a drain ended its
	// catch-up wait for the overlap lease or, under RunNow, the caller or a closing lease manager cancelled it.
	Stopped Reason = "stopped"
	// LeadershipLost reports a Cancelled scheduled run whose context ended while the scheduler was not stopping,
	// because leadership was lost. RunNow never reports it.
	LeadershipLost Reason = "leadership_lost"
	// OverlapLost reports that a run lost its overlap lease while its callbacks were active.
	OverlapLost Reason = "overlap_lost"
	// OverlapBusy reports an occurrence skipped because an earlier run of a WithoutOverlap schedule was active.
	OverlapBusy Reason = "overlap_busy"
	// CoordinationFailed reports that the overlap lease could not be acquired, or that lease handling failed
	// after an otherwise successful run.
	CoordinationFailed Reason = "coordination_failed"
	// CapacityReached reports an occurrence skipped because every Config.Concurrency slot stayed busy for
	// Config.CapacityWait.
	CapacityReached Reason = "capacity_reached"
	// Missed reports an occurrence of a schedule without catch-up that was later than Config.Grace.
	Missed Reason = "missed"
	// BacklogLimited reports the older occurrences dropped beyond CatchUp.Max, as one record naming the oldest.
	BacklogLimited Reason = "backlog_limited"
	// ClockFailed reports that Config.Clock panicked or gave an unsupported time when a scheduled run finished.
	ClockFailed Reason = "clock_failed"
	// Filtered records an occurrence whose Options.When predicate declined it.
	Filtered Reason = "filtered"
)

// Record is bounded process-local operational history, not a durable ledger.
// It deliberately contains classifications instead of arbitrary callback errors.
type Record struct {
	Execution  ExecutionID
	Invocation Invocation
	State      State
	Reason     Reason
	StartedAt  time.Time
	FinishedAt time.Time
}

// ScheduleStatus reports one schedule's enabled state, next occurrence, and active count.
type ScheduleStatus struct {
	ID      ID
	Enabled bool
	Next    time.Time
	Active  int
}

// Snapshot is an owned view of scheduler status and bounded process-local history.
type Snapshot struct {
	Running                bool
	Stopping               bool
	Leader                 bool
	Active                 int
	LeadershipAcquisitions uint64
	LeadershipLosses       uint64
	CoordinationFailures   uint64
	Schedules              []ScheduleStatus
	History                []Record
}

// Snapshot copies status/history under one lock and can be used from callbacks.
// Authorize any operational endpoint exposing attribution or occurrence IDs.
func (s *Scheduler) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{Running: s.running, Stopping: s.stopped, Leader: s.leader, Active: s.active,
		LeadershipAcquisitions: s.acquisitions, LeadershipLosses: s.losses, CoordinationFailures: s.coordinationFailures,
		Schedules: slices.Clone(s.status), History: slices.Clone(s.history)}
}
func (s *Scheduler) record(record Record) {
	if len(s.history) == s.config.MaxHistory {
		copy(s.history, s.history[1:])
		s.history[len(s.history)-1] = record
	} else {
		s.history = append(s.history, record)
	}
}
