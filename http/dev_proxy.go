package http

import (
	"fmt"
	"net"
	stdhttp "net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// DevProxyFallback declares a fallback under prefix that proxies unmatched
// requests to a frontend development server, such as Vite, listening on
// 127.0.0.1:port. The target is always loopback. Documents selected by
// navigation receive the runtime data through SPARuntime.WrapProxy, which owns
// the request and response header handling; upgrades such as hot reload pass
// through and outlive the request timeout until the server starts to stop. An unreachable server answers 502 with a plain-text explanation.
// id, prefix, config exclusions and navigation are the application's routing
// rules. Declare it with Builder.Fallback or Router.WithFallbacks in
// development only; serve built portals with a SPA.
// Example: http.DevProxyFallback("web.admin.dev", admin, 5173, runtimeData, isNavigation, http.DefaultFallbackConfig())
func DevProxyFallback(id RouteID, prefix PathPrefix, port uint16, runtime SPARuntime, navigation func(*stdhttp.Request) bool, config FallbackConfig) (Fallback, error) {
	if port == 0 || navigation == nil {
		return Fallback{}, safeerror.NewFault(fault.Invalid, fmt.Sprintf("development proxy %q requires a port and a navigation predicate", string(id)))
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ErrorHandler: func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ error) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(stdhttp.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "The development server for %s is not reachable at %s. Start it and reload.\n", id, target.Host)
		},
	}
	handler, err := runtime.WrapProxy(proxy, navigation)
	if err != nil {
		return Fallback{}, safeerror.Prefix(fmt.Sprintf("invalid development proxy %q", string(id)), err)
	}
	fallback := DefineFallback(id, prefix, devUpgrade(handler), config)
	if err := fallback.Validate(); err != nil {
		return Fallback{}, safeerror.Prefix(fmt.Sprintf("invalid development proxy %q", string(id)), err)
	}
	return fallback, nil
}

// devUpgrade drops the kernel's request deadline from an upgrade request, which
// would otherwise cut a hot-reload connection after RequestTimeout.
func devUpgrade(next stdhttp.Handler) stdhttp.Handler {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		scope := requestScopeFrom(r.Context())
		upgrade := r.Header.Get("Upgrade") != "" && strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
		if !upgrade || scope == nil || scope.kernel.parent == nil {
			next.ServeHTTP(w, r)
			return
		}
		ctx, release := scope.kernel.upgradeContext(r.Context())
		defer release()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
