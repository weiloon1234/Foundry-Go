package application

import "github.com/weiloon1234/Foundry-Go/internal/failuretext"

// FailureTextSettings adds the error text of a failure to its log record, for
// local diagnosis: of a request's server failure, of a job attempt that failed in
// a worker and of a failed scheduled run. A worker or scheduler process uses it
// without HTTP. Build refuses it unless the namespace environment is exactly
// "development" or "testing". Responses, observations, telemetry and error
// reporters stay redacted.
// Example: settings.HTTP.FailureText.Enabled = true.
type FailureTextSettings struct {
	// Enabled adds the bounded error text to the failure logs of requests, jobs and scheduled runs; only a
	// development or testing environment accepts it.
	Enabled bool
}

// prepareFailureText grants nothing when disabled. It checks the environment in
// every process, with or without HTTP.
func prepareFailureText(s Settings) (failuretext.Grant, error) {
	if !s.HTTP.FailureText.Enabled {
		return failuretext.Grant{}, nil
	}
	return failuretext.Local(s.Services.Namespace.Environment)
}
