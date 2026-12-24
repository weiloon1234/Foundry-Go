// Package callback isolates extension failures without formatting panic payloads.
package callback

import (
	"runtime"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// maxPanicFrames bounds retained panic locations; the innermost frames matter.
const maxPanicFrames = 32

// Invoke catches panics and preserves ordinary callback error identity.
// runtime.Goexit still exits this goroutine; use Isolated when it must be caught.
// A contained panic keeps its source frames, never its recovered value.
func Invoke(operation string, fn func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = safeerror.Panic(operation+" panicked", panicFrames())
		}
	}()
	return Returned(operation, fn())
}

// Returned applies Invoke's error policy after a trusted framework callback.
// It never inspects or formats application causes. Fast paths call it only when
// a failure occurs, retaining the same diagnostic and classification as Invoke.
func Returned(operation string, err error) error {
	if err != nil {
		// An inner owned callback already contained this failure. Keep its
		// concrete classification so an outer boundary need not inspect
		// arbitrary application error methods to discover the panic/Goexit.
		if safeerror.IsPanic(err) {
			return err
		}
		return safeerror.Prefix(operation, err)
	}
	return nil
}

// Isolated runs a callback in an owned goroutine and waits for its actual exit.
// It catches Goexit as well as panic. It never abandons an uncooperative callback
// or claims its resources have been released when it is still running.
func Isolated(operation string, fn func() error) error {
	result := make(chan error, 1)
	go func() {
		var err error
		returned := false
		defer func() {
			if !returned {
				err = safeerror.NewFault(fault.Panicked, operation+" exited without returning")
			}
			result <- err
		}()
		err = Invoke(operation, fn)
		returned = true
	}()
	return <-result
}

// ReserveStack is for the start of an isolated callback that runs much code, such
// as native JSON. A new goroutine has a small stack, which Go doubles with a copy
// whenever it is full. This takes a large one at once.
func ReserveStack() {
	var frame [14 << 10]byte // 16 KiB is the largest stack that Go keeps for reuse.
	touch(&frame)
}

//go:noinline
func touch(frame *[14 << 10]byte) { frame[0] = 1 }

// panicFrames runs inside Invoke's deferred recovery, where the panicking
// goroutine's stack is still intact. It records function/file/line only.
func panicFrames() []fault.Frame {
	var pcs [maxPanicFrames + 16]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	result := make([]fault.Frame, 0, 8)
	started := false
	for {
		frame, more := frames.Next()
		// Skip the runtime's panic machinery above the panicking frame.
		if !started && (strings.HasPrefix(frame.Function, "runtime.") || frame.Function == "") {
			if !more {
				break
			}
			continue
		}
		started = true
		result = append(result, fault.Frame{Function: frame.Function, File: frame.File, Line: frame.Line})
		if !more || len(result) == maxPanicFrames {
			break
		}
	}
	return result
}
