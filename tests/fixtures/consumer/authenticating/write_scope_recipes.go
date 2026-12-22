package authenticating

import (
	"testing"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/auth"
	appstest "github.com/weiloon1234/Foundry-Go/testkit/application"
)

// doc-example:begin assert-write-scopes
func AssertAccountWriteScopes(t testing.TB, app *application.App, guard auth.GuardName, scopes auth.AccessScopes[models.User]) {
	t.Helper()
	appstest.AssertWriteScopes(t, app,
		[]appstest.ScopeSet{appstest.GuardScopes(guard, scopes)},
		appstest.SigningOut("accounts.logout", "ends only the caller's session"),
		appstest.ReadOverPost("accounts.realtime-ticket", "mints a short-lived ticket and changes no data"),
	)
}

// doc-example:end assert-write-scopes
