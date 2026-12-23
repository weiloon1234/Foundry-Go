package cli

import (
	"context"
	"encoding/json"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// startAnswer is the JSON line that ends a start check. Error is the framework's
// own text and is absent when an application error ended the command. Diagnostic
// holds framework fault texts and type names. Neither shows the text of an
// application error.
type startAnswer struct {
	CanStart   bool              `json:"can_start"`
	Error      string            `json:"error,omitempty"`
	Diagnostic *fault.Diagnostic `json:"diagnostic,omitempty"`
}

// checkStart answers whether run gets to the start of its application. An error
// after that point belongs to the end of the check: the application refuses to
// start with one, and the command then cleans up.
func checkStart(ctx context.Context, streams Streams, run func(context.Context, Streams) error) error {
	checked, check := lifecycle.WithStartCheck(ctx)
	out := streams.Out
	streams.Out = streams.Err
	err := run(checked, streams)
	answer := startAnswer{CanStart: check.Reached()}
	if answer.CanStart {
		err = nil
	} else {
		if err == nil {
			err = safeerror.NewFault(fault.Invalid, "the command ended without starting an application")
		}
		answer.Error, _ = safeerror.Text(err)
		diagnostic := errordiag.Describe(err)
		answer.Diagnostic = &diagnostic
	}
	var writeErr error
	if failed := callback.Isolated("write CLI start check", func() error { writeErr = json.NewEncoder(out).Encode(answer); return nil }); failed != nil {
		writeErr = failed
	}
	return safeerror.Join("start check failed", err, writeErr)
}
