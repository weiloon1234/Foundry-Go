package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type failureTextKey struct{}

// WithFailureText adds application error text, bounded to 4 KiB, to the request
// log record of each server failure. It never reaches the response, the request
// observation, telemetry or error reporters. The grant's type is internal:
// configured application assembly supplies it for http.failure_text.enabled.
func WithFailureText(grant failuretext.Grant) ServerOption {
	return func(o *serverOptions) error {
		if !grant.Granted() || o.failureText {
			return safeerror.NewFault(fault.Invalid, "HTTP failure text requires one local-environment grant")
		}
		o.failureText = true
		return nil
	}
}

func failureTextEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(failureTextKey{}).(bool)
	return enabled
}
