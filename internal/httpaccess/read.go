// Package httpaccess seals the framework-owned read exception across packages.
package httpaccess

// ReadOnly can only be implemented by embedding Read inside the framework.
type ReadOnly interface{ frameworkRead() }

// Read marks a rule used by a framework-owned read route.
type Read struct{}

func (Read) frameworkRead() {}
