package application

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/failuretext"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// FailureTextSettings adds the error text of a server failure to its request log
// record, for local diagnosis. Build refuses it unless the namespace environment
// is exactly "development" or "testing". Responses, observations, telemetry and
// error reporters stay redacted.
// Example: settings.HTTP.FailureText.Enabled = true.
type FailureTextSettings struct {
	// Enabled adds the bounded error text to server failure logs; only a development or testing environment accepts it.
	Enabled bool
}

// prepareFailureText returns no option when disabled.
func prepareFailureText(s Settings) (http.ServerOption, error) {
	if !s.HTTP.FailureText.Enabled {
		return nil, nil
	}
	if !s.HTTP.Enabled {
		return nil, safeerror.NewFault(fault.Invalid, "http.failure_text requires HTTP")
	}
	grant, err := failuretext.Local(s.Services.Namespace.Environment)
	if err != nil {
		return nil, err
	}
	return http.WithFailureText(grant), nil
}
