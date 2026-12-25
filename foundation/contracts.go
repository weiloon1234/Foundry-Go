// Package foundation owns application assembly and lifecycle contracts shared
// by all Foundry kernels. It does not depend on concrete infrastructure drivers.
package foundation

import (
	"context"
	"strconv"
	"strings"
	"unicode"

	safeinvoke "github.com/weiloon1234/Foundry-Go/internal/callback"
)

// ProviderID identifies an application module or plugin contribution.
type ProviderID string

// TaskID identifies an owned background operation within its provider scope. It
// must not be empty or contain spaces or control characters.
type TaskID string

// ResourceID identifies an owned cleanup within its provider scope. It must not be
// empty or contain spaces or control characters.
type ResourceID string

// KernelKind selects one of the framework's five runtime kernels.
type KernelKind string

const (
	// HTTP selects the kernel that serves HTTP; pass it to App.Run to start the server.
	HTTP KernelKind = "http"
	// CLI selects the one-shot command kernel. It must run alone, and cancelling its context stays an
	// error.
	CLI KernelKind = "cli"
	// Worker selects the kernel that runs queued jobs.
	Worker KernelKind = "worker"
	// Scheduler selects the kernel that runs scheduled tasks.
	Scheduler KernelKind = "scheduler"
	// WebSocket selects the kernel that serves the WebSocket hub on its own HTTP listener.
	WebSocket KernelKind = "websocket"
)

func (k KernelKind) valid() bool {
	switch k {
	case HTTP, CLI, Worker, Scheduler, WebSocket:
		return true
	default:
		return false
	}
}

// Kernel owns its accept/work loop and must cooperate with cancellation. Shared
// infrastructure remains alive until the loop and managed tasks have finished.
type Kernel interface {
	// Run runs the kernel with the supplied context.
	Run(context.Context) error
}

// KernelFunc adapts a function to a kernel.
type KernelFunc func(context.Context) error

// Run calls the kernel function.
func (f KernelFunc) Run(ctx context.Context) error { return f(ctx) }

// KernelFactory constructs a kernel from resolved services after providers boot.
type KernelFactory func(*Runtime) (Kernel, error)

// Provider registers constructors and kernel factories. Register must not open
// resources or start goroutines; resource acquisition belongs in Boot.
type Provider interface {
	// ID returns the provider's identifier.
	ID() ProviderID
	// Register registers the provider's declarations with its registrar.
	Register(*Registrar) error
}

// Dependent declares providers that must register and boot before this one.
type Dependent interface {
	// Dependencies returns the provider identifiers required by this provider.
	Dependencies() []ProviderID
}

// Booter optionally acquires resources after all services have been resolved.
// Register each acquired resource with Runtime.OnShutdown before continuing so
// partial startup failures are cleaned up by the framework.
type Booter interface {
	// Boot boots the provider with its runtime and context.
	Boot(context.Context, *Runtime) error
}

// Module is a small function-based provider for application composition.
type Module struct {
	Name       ProviderID
	Requires   []ProviderID
	OnRegister func(*Registrar) error
	OnBoot     func(context.Context, *Runtime) error
}

// ID returns the module's provider name.
func (m Module) ID() ProviderID { return m.Name }

// Dependencies returns a copy of the required provider identifiers.
func (m Module) Dependencies() []ProviderID { return append([]ProviderID(nil), m.Requires...) }

// Register calls OnRegister when supplied; otherwise it succeeds.
func (m Module) Register(r *Registrar) error {
	if m.OnRegister != nil {
		return m.OnRegister(r)
	}
	return nil
}

// Boot calls OnBoot when supplied; otherwise it succeeds.
func (m Module) Boot(ctx context.Context, r *Runtime) error {
	if m.OnBoot != nil {
		return m.OnBoot(ctx, r)
	}
	return nil
}

func validName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func invalidName(kind, name string, owner ProviderID) string {
	return "invalid " + kind + " ID " + strconv.Quote(name) + " of provider " + string(owner) + ": it must not be empty or contain spaces or control characters"
}

// invoke isolates extension panics. Panic payloads are deliberately not included
// in returned diagnostics because they can contain credentials or request data.
func invoke(operation string, callback func() error) (err error) {
	return safeinvoke.Invoke(operation, callback)
}
