package http

import (
	"context"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/filename"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// maxFailureTextBytes bounds the error text added to one request log record.
const maxFailureTextBytes = 4 << 10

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

// failureText joins the distinct messages of an error chain. Error methods are
// application code, so they run isolated and each panic is contained.
func failureText(err error) string {
	const unavailable = "(error text unavailable)"
	var out strings.Builder
	add := func(text string) {
		if text == "" || strings.Contains(out.String(), text) {
			return
		}
		if out.Len() > 0 {
			text = " | " + text
		}
		out.WriteString(filename.Truncate(text, maxFailureTextBytes-out.Len()))
	}
	complete := false
	if failed := callback.Isolated("HTTP failure text", func() error {
		complete = errorgraph.Walk(err, func(current error) bool {
			if callback.Invoke("HTTP failure text", func() error { add(current.Error()); return nil }) != nil {
				add(unavailable)
			}
			return out.Len() < maxFailureTextBytes
		})
		return nil
	}); failed != nil || !complete {
		add(unavailable)
	}
	return out.String()
}
