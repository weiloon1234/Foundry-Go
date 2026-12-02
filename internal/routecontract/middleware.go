package routecontract

// PresentationMiddleware records that a framework constructor preserves strict
// response presentation. Middleware embeds it privately across package boundaries.
type PresentationMiddleware struct{ audited bool }

// AuditedPresentation identifies a framework-owned constructor that preserves strict responses.
func AuditedPresentation() PresentationMiddleware { return PresentationMiddleware{audited: true} }

func (m *PresentationMiddleware) auditPresentation()         { *m = AuditedPresentation() }
func (m PresentationMiddleware) preservesPresentation() bool { return m.audited }

// Audited marks a middleware at its framework-owned construction site.
func Audited[M interface{ preservesPresentation() bool }, P interface {
	*M
	auditPresentation()
}](m M) M {
	P(&m).auditPresentation()
	return m
}

// PreservesPresentation reports whether the concrete configuration was audited.
func PreservesPresentation[M interface{ preservesPresentation() bool }](m M) bool {
	return m.preservesPresentation()
}
