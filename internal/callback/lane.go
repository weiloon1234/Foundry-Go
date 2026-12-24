package callback

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Lane is Isolated for an owner that calls one callback after another. The
// callbacks share a goroutine, so that each costs a switch to it instead of a
// goroutine of its own. The zero value is ready to use and Close ends it.
//
// The calls of one lane must not overlap. A callback that leaves its goroutine
// locked to a thread (runtime.LockOSThread) leaves it so for the callbacks after
// it, and Go ends that thread together with the goroutine, as it does for Isolated.
//
// The switch uses channels, because Go ends the whole program when a goroutine
// switches with iter.Pull after either side has locked or unlocked its thread.
type Lane struct {
	calls   chan laneCall
	results chan laneResult
}

type laneCall struct {
	operation string
	fn        func() error
}

type laneResult struct {
	err    error
	exited bool
}

// Isolated has the contract of the function Isolated. A callback that calls
// runtime.Goexit takes the shared goroutine with it, and the next call starts
// another one.
func (l *Lane) Isolated(operation string, fn func() error) error {
	if l.calls == nil {
		l.calls, l.results = make(chan laneCall), make(chan laneResult)
		go serveLane(l.calls, l.results)
	}
	l.calls <- laneCall{operation, fn}
	result := <-l.results
	if result.exited {
		l.calls, l.results = nil, nil
	}
	return result.err
}

// Close waits until the shared goroutine has nothing left to run.
func (l *Lane) Close() {
	if l.calls == nil {
		return
	}
	calls, results := l.calls, l.results
	l.calls, l.results = nil, nil
	close(calls)
	<-results
}

func serveLane(calls <-chan laneCall, results chan<- laneResult) {
	var call laneCall
	returned := true
	defer func() {
		if returned {
			close(results)
			return
		}
		// The callback's own deferred calls have run.
		results <- laneResult{safeerror.NewFault(fault.Panicked, call.operation+" exited without returning"), true}
	}()
	for call = range calls {
		returned = false
		err := Invoke(call.operation, call.fn)
		returned = true
		call.fn = nil
		results <- laneResult{err: err}
	}
}
