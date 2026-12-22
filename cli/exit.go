package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
)

// ExitCode is a process exit status.
type ExitCode int

const (
	// Success is the exit code of a nil error or a clean help result.
	Success ExitCode = 0
	// Failure is the exit code of any error that no other code classifies, including an error whose
	// inspection is incomplete.
	Failure ExitCode = 1
	// InvalidUsage is the exit code of an error that carries a *UsageError, as Usage and InvalidArguments create,
	// and matches neither context.DeadlineExceeded nor context.Canceled.
	InvalidUsage ExitCode = 2
	// TimedOut is the exit code of an error that matches context.DeadlineExceeded, even when it also matches
	// context.Canceled or carries a usage error.
	TimedOut ExitCode = 124
	// Interrupted is the exit code of an error that matches context.Canceled, such as after SIGINT or SIGTERM
	// cancels the context, and does not match context.DeadlineExceeded.
	Interrupted ExitCode = 130
)

// Status treats only a clean help result as success. A joined help/write error
// remains a failure. Classifying a custom error is isolated from panic/Goexit;
// cyclic or excessively large/deep error graphs return Failure. Custom error
// methods must return and perform shallow Is/As comparisons.
func Status(err error) ExitCode {
	if err == nil || err == flag.ErrHelp {
		return Success
	}
	code := Failure
	if inspect := callback.Isolated("classify CLI result", func() error {
		complete := errorgraph.Walk(err, func(current error) bool {
			if errorgraph.Matches(current, context.DeadlineExceeded) {
				code = TimedOut
				return false
			}
			if errorgraph.Matches(current, context.Canceled) {
				code = Interrupted
			}
			if code == Failure {
				if _, ok := errorgraph.AsShallow[*UsageError](current); ok {
					code = InvalidUsage
				}
			}
			return true
		})
		if !complete {
			code = Failure
		}
		return nil
	}); inspect != nil {
		return Failure
	}
	return code
}

// Report writes an execution error once and returns its process exit code. The
// application's main function owns os.Exit and signal handling. A write failure
// or a misbehaving custom Error method is itself a failed report.
// Report is an intentional operator-facing presentation boundary: it calls the
// supplied error's Error method inside callback isolation. It does not promise
// runtime report redaction; callers choose the error text they present.
func Report(output io.Writer, err error) ExitCode {
	code := Status(err)
	if code == Success {
		return code
	}
	if output == nil {
		return Failure
	}
	if report := callback.Isolated("report CLI result", func() error { _, writeErr := fmt.Fprintln(output, err.Error()); return writeErr }); report != nil {
		return Failure
	}
	return code
}
