package authenticating

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/auth"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// doc-example:begin capability
var ManageAccount = auth.NewCapability(auth.DefinePermission("account.manage", func(_ context.Context, user models.User) (bool, error) {
	return user.Status == models.StatusActive, nil
}), auth.ScopeWrites)

// ManagedProfile requires the account.manage scope and permission.
func ManagedProfile(endpoint ProfileDeclaration, binding foundryhttp.GuardBinding[models.User]) ProfileEndpoint {
	return foundryhttp.Authenticated(endpoint, binding, foundryhttp.AllOf(foundryhttp.Holds(ManageAccount)))
}

// doc-example:end capability
