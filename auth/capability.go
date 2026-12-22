package auth

// Capability is one permission and the access scope of the same name, declared
// once, for a rule that needs both. The permission decides for the actor and the
// scope limits the credential; neither replaces the other. Register its
// Permission, and include its Scope in the scopes the guard issues.
type Capability[M any] struct {
	permission Permission[M]
	scope      AccessScope[M]
}

// NewCapability declares the scope named after permission, with effect. An
// invalid permission name or effect is reported where the permission is
// registered or the scope set is built.
//
// Example: var PagesManage = auth.NewCapability(auth.DefinePermission("pages.manage", isEditor), auth.ScopeWrites)
func NewCapability[M any](permission Permission[M], effect ScopeEffect) Capability[M] {
	return Capability[M]{permission: permission, scope: DefineAccessScope[M](AccessScopeName(permission.Name())).WithEffect(effect)}
}

// Permission returns the declared permission.
func (c Capability[M]) Permission() Permission[M] { return c.permission }

// Scope returns the access scope that shares the permission's name.
func (c Capability[M]) Scope() AccessScope[M] { return c.scope }
