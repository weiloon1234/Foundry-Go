package redis

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"syscall"

	driver "github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/logging"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/redisreply"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// The driver prints each failed dial to standard error, beside the application's log. The same
// failure reaches the caller, who reports it. The driver's other records have no other reader and stay.
func init() {
	driver.SetLogger(logging.NewBlacklistLogger([]string{"redis: connection pool: failed to dial after"}))
}

// classify never formats server/transport errors, which can include credentials
// or payloads. The cause remains available for deliberate internal inspection.
// A command that completed successfully is a success even when its deadline
// expired after the reply arrived; only a failed command reports the context.
func classify(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	err = safeerror.Reveal("Redis operation failed", err)
	if ctx.Err() != nil {
		return safeerror.Wrap("Redis operation failed", safeerror.Join("Redis operation failed", ctx.Err(), err))
	}
	var existing *fault.Error
	if callback.ErrorAs(err, &existing) {
		return safeerror.Wrap("Redis operation failed", err)
	}
	if callback.ErrorIs(err, context.Canceled) || callback.ErrorIs(err, context.DeadlineExceeded) {
		return safeerror.Wrap("Redis operation failed", err)
	}
	if callback.ErrorIs(err, driver.ErrClosed) {
		return safeerror.WrapFault(fault.Closed, "Redis connection is closed", err)
	}
	if callback.ErrorIs(err, driver.ErrPoolTimeout) || callback.ErrorIs(err, driver.ErrPoolExhausted) {
		return safeerror.WrapFault(fault.Overloaded, "every Redis connection is in use", err)
	}
	var timeout net.Error
	timedOut := false
	inspected := callback.Isolated("Redis timeout classification", func() error {
		if callback.ErrorAs(err, &timeout) {
			timedOut = timeout.Timeout()
		}
		return nil
	})
	if inspected == nil && timedOut {
		return safeerror.WrapFault(fault.Timeout, "Redis operation timed out", err)
	}
	text, _ := failureCause(err)
	return safeerror.WrapFailure(fault.Internal, text, err)
}

// failureCause names the cause of a failed operation with a fixed text and reports
// whether it can pass without a change of the configuration, so that Start waits for it.
// It takes the first cause that one bounded walk finds.
func failureCause(err error) (text string, passing bool) {
	inspected := callback.Isolated("inspect Redis failure", func() error {
		errorgraph.Walk(err, func(current error) bool {
			text, passing = nodeCause(current)
			return text == ""
		})
		return nil
	})
	if inspected != nil || text == "" {
		return "Redis operation failed", false
	}
	return text, passing
}

func nodeCause(err error) (text string, passing bool) {
	if reply, ok := errorgraph.AsShallow[driver.Error](err); ok {
		if refusal, known := redisreply.Find(reply.Error()); known {
			return refusal.Cause, refusal.Passing
		}
	}
	if failure, ok := errorgraph.AsShallow[*net.OpError](err); ok && failure.Op == "dial" {
		return "Redis is not reachable", true
	}
	if _, ok := errorgraph.AsShallow[*tls.CertificateVerificationError](err); ok {
		return "the certificate of the Redis server was not accepted", false
	}
	for _, lost := range [...]error{io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE} {
		if errorgraph.Matches(err, lost) {
			// A server without a free client slot answers and closes; the driver reports only the end.
			return "Redis closed the connection (it stopped or has no free client slot)", true
		}
	}
	return "", false
}
