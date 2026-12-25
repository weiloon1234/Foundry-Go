// Package failuretext owns the rule for adding application error text to the
// failure logs of requests, job attempts and scheduled runs. Only a local
// environment can create the grant, and code outside the framework cannot name
// its type.
package failuretext

import (
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Grant permits error text in failure logs. Its zero value permits nothing.
type Grant struct{ local bool }

// Local returns a grant for exactly the "development" and "testing"
// environments. There is deliberately no override for any other environment.
func Local(environment string) (Grant, error) {
	if LocalEnvironment(environment) {
		return Grant{local: true}, nil
	}
	return Grant{}, safeerror.NewFault(fault.Invalid, `http.failure_text.enabled is allowed only in the "development" or "testing" environment`)
}

// LocalEnvironment reports whether environment is exactly "development" or
// "testing". Every setting that exposes local diagnostic detail shares it.
func LocalEnvironment(environment string) bool {
	return environment == "development" || environment == "testing"
}

// Granted reports whether Local created this grant.
func (g Grant) Granted() bool { return g.local }
