package websocket

import (
	"context"
	stdhttp "net/http"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ServerConfig declares the HTTP listener, upgrade path and middleware for a WebSocket
// server.
type ServerConfig struct {
	// HTTP holds the address, timeouts and limits of the dedicated listener. The default address is
	// 127.0.0.1:8080.
	HTTP foundryhttp.ServerConfig
	// Path is the exact static path that accepts upgrades; default /ws.
	Path string
	// Middleware wraps the listener's handler, the first item outermost, so it runs before the
	// upgrade's origin check. Nil is allowed.
	Middleware []foundryhttp.Middleware
}

// DefaultServerConfig returns default HTTP server settings with the WebSocket path /ws.
func DefaultServerConfig() ServerConfig {
	return ServerConfig{HTTP: foundryhttp.DefaultServerConfig(), Path: "/ws"}
}

// Validate checks HTTP settings, the static upgrade path and middleware declarations.
func (c ServerConfig) Validate() error {
	if err := c.HTTP.Validate(); err != nil {
		return err
	}
	if _, err := foundryhttp.PathURL(foundryhttp.StaticPath(c.Path), foundryhttp.NoPath{}); err != nil {
		return err
	}
	for _, middleware := range c.Middleware {
		if err := middleware.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Module registers the WebSocket kernel and an injectable Hub. HTTP middleware
// wraps the exact upgrade route; trusted proxy/public-origin policy can therefore
// run before origin validation. List providers owning borrowed services in requires.
func Module(name foundation.ProviderID, key foundation.Key[*Hub], config ServerConfig, requires []foundation.ProviderID, construct func(foundation.Resolver) (*Hub, error)) foundation.Module {
	return DeclaredModule(name, key, config, requires, func(r foundation.Resolver) (*Hub, []foundryhttp.Middleware, error) {
		if construct == nil {
			return nil, nil, safeerror.NewFault(fault.Invalid, "WebSocket module requires a hub factory")
		}
		hub, err := construct(r)
		return hub, nil, err
	})
}

// DeclaredModule allows domain declarations to provide upgrade middleware during
// pure construction while preserving the same single-server kernel ownership.
func DeclaredModule(name foundation.ProviderID, key foundation.Key[*Hub], config ServerConfig, requires []foundation.ProviderID, construct func(foundation.Resolver) (*Hub, []foundryhttp.Middleware, error)) foundation.Module {
	type declaredHub struct {
		hub     *Hub
		handler stdhttp.Handler
	}
	declarations := foundation.NewKey[declaredHub](string(name) + ".declared")

	config.HTTP = config.HTTP.Snapshot()
	config.Middleware = slices.Clone(config.Middleware)
	return foundation.Module{Name: name, Requires: slices.Clone(requires), OnRegister: func(r *foundation.Registrar) error {
		if construct == nil {
			return safeerror.NewFault(fault.Invalid, "WebSocket module requires a hub factory")
		}
		if err := config.Validate(); err != nil {
			return err
		}
		if err := foundation.Factory(r, declarations, func(resolver foundation.Resolver) (declaredHub, error) {
			hub, middleware, err := construct(resolver)
			if err != nil {
				return declaredHub{}, err
			}
			if hub == nil || hub.done == nil {
				return declaredHub{}, safeerror.NewFault(fault.Invalid, "WebSocket factory returned no hub")
			}
			route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "foundry.websocket", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath(config.Path))
			router, err := foundryhttp.NewRouter(foundryhttp.HandleRaw(route, func(w stdhttp.ResponseWriter, request *stdhttp.Request, _ foundryhttp.NoPath) {
				hub.ServeHTTP(w, request)
			}))
			if err != nil {
				return declaredHub{}, err
			}
			handler, err := foundryhttp.ApplyMiddleware(router, append(slices.Clone(config.Middleware), middleware...)...)
			if err != nil {
				return declaredHub{}, err
			}
			return declaredHub{hub, handler}, nil
		}); err != nil {
			return err
		}
		if err := foundation.Factory(r, key, func(resolver foundation.Resolver) (*Hub, error) {
			d, err := foundation.Resolve(resolver, declarations)
			return d.hub, err
		}); err != nil {
			return err
		}
		return r.Kernel(foundation.WebSocket, func(runtime *foundation.Runtime) (foundation.Kernel, error) {
			hub, err := foundation.Resolve(runtime.Services(), key)
			if err != nil {
				return nil, err
			}
			if hub == nil || hub.done == nil {
				return nil, safeerror.NewFault(fault.Invalid, "WebSocket factory returned no hub")
			}
			d, err := foundation.Resolve(runtime.Services(), declarations)
			if err != nil {
				return nil, err
			}

			server, err := foundryhttp.Prepare(d.handler, config.HTTP, runtime.Logger())
			if err != nil {
				return nil, err
			}
			hub.logger.CompareAndSwap(nil, runtime.Logger())
			hub.mu.Lock()
			if hub.server != nil || hub.closing {
				hub.mu.Unlock()
				return nil, safeerror.NewFault(fault.Conflict, "WebSocket hub already belongs to a server or is stopping")
			}
			hub.server = server
			close(hub.serverSelected)
			hub.mu.Unlock()
			return foundation.KernelFunc(func(ctx context.Context) error {
				ctx, unlink := contextlink.Link(ctx, hub.ctx)
				defer unlink()
				stop := context.AfterFunc(ctx, hub.beginStop)
				defer stop()
				if err := hub.Start(ctx); err != nil {
					return safeerror.Join("operation failed", err, hub.Stop(context.Background()))
				}
				err := server.Run(ctx)
				return safeerror.Join("operation failed", err, hub.Stop(context.Background()))
			}), nil
		})
	}, OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
		hub, err := foundation.Resolve(r.Services(), key)
		if err != nil {
			return err
		}
		if err := r.OnShutdown("hub", func(ctx context.Context) error {
			err := hub.Stop(ctx)
			<-hub.Done()
			return safeerror.Join("operation failed", err, hub.Stop(context.Background()))
		}); err != nil {
			return safeerror.Join("operation failed", err, hub.Stop(ctx))
		}
		return nil
	}}
}

// SharedModule constructs a Hub served by an existing HTTP kernel instead of a
// dedicated listener: mount Route on that kernel's router; Ready reports that
// server's address. Boot confirms the
// distributed subscription before the listener starts; the hub drains its
// sockets when the application lifetime ends (after any stop delay), inside the
// HTTP shutdown grace. Upgrade sockets hold HTTP request and connection
// capacity for their lifetime, so size those limits for realtime load.
func SharedModule(name foundation.ProviderID, key foundation.Key[*Hub], server foundation.Key[*foundryhttp.Server], requires []foundation.ProviderID, construct func(foundation.Resolver) (*Hub, error)) foundation.Module {
	return foundation.Module{Name: name, Requires: slices.Clone(requires), OnRegister: func(r *foundation.Registrar) error {
		if construct == nil {
			return safeerror.NewFault(fault.Invalid, "WebSocket module requires a hub factory")
		}
		return foundation.Factory(r, key, func(resolver foundation.Resolver) (*Hub, error) {
			hub, err := construct(resolver)
			if err != nil {
				return nil, err
			}
			if hub == nil || hub.done == nil {
				return nil, safeerror.NewFault(fault.Invalid, "WebSocket factory returned no hub")
			}
			return hub, nil
		})
	}, OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
		hub, err := foundation.Resolve(r.Services(), key)
		if err != nil {
			return err
		}
		hub.logger.CompareAndSwap(nil, r.Logger())
		listener, err := foundation.Resolve(r.Services(), server)
		if err != nil {
			return err
		}
		hub.mu.Lock()
		if hub.server != nil || hub.closing {
			hub.mu.Unlock()
			return safeerror.NewFault(fault.Conflict, "WebSocket hub already belongs to a server or is stopping")
		}
		hub.server = listener
		close(hub.serverSelected)
		hub.mu.Unlock()
		if err := r.OnShutdown("hub", func(ctx context.Context) error {
			err := hub.Stop(ctx)
			<-hub.Done()
			return safeerror.Join("operation failed", err, hub.Stop(context.Background()))
		}); err != nil {
			return safeerror.Join("operation failed", err, hub.Stop(ctx))
		}
		context.AfterFunc(r.Context(), hub.beginStop)
		return hub.Start(ctx)
	}}
}

// Route serves this Hub's upgrades on an application router at an exact static
// path. Middleware wraps only the upgrade; router-wide middleware also applies.
func Route(hub *Hub, path string, middleware ...foundryhttp.Middleware) foundryhttp.RouteRegistration {
	if hub == nil || hub.done == nil {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "WebSocket route requires a hub"))
	}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "foundry.websocket", Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath(path))
	var handler stdhttp.Handler = stdhttp.HandlerFunc(hub.ServeHTTP)
	if len(middleware) > 0 {
		wrapped, err := foundryhttp.ApplyMiddleware(handler, slices.Clone(middleware)...)
		if err != nil {
			return foundryhttp.InvalidRouteRegistration(err)
		}
		handler = wrapped
	}
	return foundryhttp.HandleRaw(route, func(w stdhttp.ResponseWriter, request *stdhttp.Request, _ foundryhttp.NoPath) {
		handler.ServeHTTP(w, request)
	})
}

// Ready waits for this Hub's Module-selected listener and returns its bound
// address. Manually embedded HTTP handlers use their host's readiness API.
func (h *Hub) Ready(ctx context.Context) (string, error) {
	if h == nil || h.done == nil || ctx == nil {
		return "", safeerror.NewFault(fault.Invalid, "WebSocket readiness requires a hub and context")
	}
	ctx, unlink := contextlink.Link(ctx, h.ctx)
	defer unlink()
	select {
	case <-h.serverSelected:
		return h.server.Ready(ctx)
	default:
	}
	select {
	case <-h.serverSelected:
	case <-h.done:
		return "", codeFailure(Stopping)
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return h.server.Ready(ctx)
}
