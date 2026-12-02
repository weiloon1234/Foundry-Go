package http

import (
	"context"
	stdhttp "net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const assetParameter = "asset"

type assetRoutePath struct{ Value AssetPath }

// AssetMount declares one named GET/HEAD subtree. Register contributes it to
// NewRouter; URL encodes an AssetPath through the same prefix declaration.
type AssetMount struct {
	assets             *Assets
	route              Route[assetRoutePath]
	prefix             string
	navigationFallback stdhttp.Handler
}

// Mount declares a public GET subtree for assets under prefix, retaining invalid-prefix
// errors for validation.
func (a *Assets) Mount(id RouteID, prefix string) AssetMount {
	normalized, err := assetPrefix(prefix)
	route := DefineRoute(RouteSpec{ID: id, Method: GET, Access: Public}, DefinePath(normalized+"/{"+assetParameter+"...}", Param(assetParameter, StringPath[AssetPath](), func(p *assetRoutePath) *AssetPath { return &p.Value })))
	if err != nil {
		route.err = err
	}
	return AssetMount{assets: a, route: route, prefix: normalized}
}
func assetPrefix(prefix string) (string, error) {
	if prefix == "/" {
		return "", nil
	}
	if !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") {
		return "", safeerror.NewFault(fault.Invalid, "asset prefix requires an absolute path without a trailing slash")
	}
	if _, err := pathValidate(StaticPath(prefix)); err != nil {
		return "", err
	}
	return prefix, nil
}

// Validate requires constructed assets and a valid route declaration.
func (m AssetMount) Validate() error {
	if m.assets == nil || m.assets.done == nil {
		return safeerror.NewFault(fault.Invalid, "asset mount requires constructed assets")
	}
	return ValidateRoute(m.route)
}

// WithMiddleware returns a mount with the supplied middleware appended to its route.
func (m AssetMount) WithMiddleware(middleware ...Middleware) AssetMount {
	m.route = ConfigureRoute(m.route, Use(middleware...))
	return m
}

// WithNavigationFallback returns a mount that delegates missing HTML navigations
// to handler inside its middleware. A nil handler disables the fallback. Routes
// and covering SPAs retain precedence; the handler owns its response headers.
func (m AssetMount) WithNavigationFallback(handler stdhttp.Handler) AssetMount {
	m.navigationFallback = handler
	return m
}

// URL formats an asset path under the mount, preserving a valid directory trailing
// slash.
func (m AssetMount) URL(name AssetPath) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	plain, trailing, err := assetPathParts(string(name))
	if err != nil {
		return "", err
	}
	location, err := RouteURL(m.route, assetRoutePath{Value: AssetPath(plain)})
	if err != nil {
		return "", err
	}
	if trailing && plain != "" {
		location += "/"
	}
	return location, nil
}

// Register creates the asset route registration, retaining validation errors and
// coordinating missing-asset fallback with mounted SPAs.
func (m AssetMount) Register() RouteRegistration {
	if err := m.Validate(); err != nil {
		return RouteRegistration{err: err}
	}
	segments, _ := routeValidate(m.route)
	info := routeInfo(m.route, segments, true)
	metadata := m.assets.description(m.prefix)
	info.Assets = &metadata
	// Static paths allow a final directory slash. All other structural path
	// validation shares the ordinary path rules; application binders are unchanged.
	return RouteRegistration{info: info, middlewares: slices.Clone(m.route.middlewares), pattern: string(GET) + " " + nativePath(segments), handoff: func(w stdhttp.ResponseWriter, r *stdhttp.Request) bool {
		// A more specific SPA owns its subtree, outside this mount and its
		// middleware: what it declines (a missing asset, an excluded path) is
		// 404, never a lookup in this outer mount.
		spa := mountSPA(r, m.prefix)
		if spa == nil || len(spa.prefix) == len(m.prefix) {
			return false
		}
		if !spa.serve(w, r) {
			writeRoutingError(w, r, NotFound)
		}
		return true
	}, handler: stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		m.serve(w, r, r.PathValue(assetParameter))
	})}
}

func (m AssetMount) serve(w stdhttp.ResponseWriter, r *stdhttp.Request, name string) {
	if err := m.assets.config.Limits.checkRange(r.Header.Values("Range")); err != nil {
		writeRoutingError(w, r, err)
		return
	}
	selection, err := m.assets.selectAsset(r.Context(), name, strings.HasSuffix(r.URL.Path, "/"))
	if err != nil {
		// An equal SPA extends this mount: it answers the mount's misses
		// inside the mount's middleware. Hits never look it up.
		if isMissingAsset(err) {
			if spa := mountSPA(r, m.prefix); spa != nil {
				if spa.serve(w, r) {
					return
				}
			} else if m.navigationFallback != nil && m.assets.config.allowed(strings.TrimSuffix(name, "/")) && IsHTMLNavigation(r, name) {
				m.navigationFallback.ServeHTTP(w, r)
				return
			}
		}
		writeRoutingError(w, r, err)
		return
	}
	m.assets.serveSelection(w, r, selection, m.assets.config.CacheControl)
}

type assetSelection struct {
	name       string
	redirect   int
	varyAccept bool
}

func (a *Assets) selectAsset(ctx context.Context, raw string, directoryURL bool) (assetSelection, error) {
	name, _, err := assetPathParts(raw)
	if err != nil {
		return assetSelection{}, BadRequest.WithCause(err)
	}
	if !a.config.allowed(name) {
		return assetSelection{}, NotFound.WithCause(nil)
	}
	lookup := name
	if lookup == "" {
		lookup = "."
	}
	info, err := a.stat(ctx, lookup)
	if err != nil {
		return assetSelection{}, err
	}
	selected := assetSelection{name: name}
	if info.mode.IsDir() {
		if a.config.Index == "" {
			return selected, NotFound.WithCause(nil)
		}
		selected.name = path.Join(name, string(a.config.Index))
		index, err := a.stat(ctx, selected.name)
		if err != nil {
			return selected, err
		}
		if !index.mode.IsRegular() {
			return selected, NotFound.WithCause(nil)
		}
		if !directoryURL {
			selected.redirect = 1
		}
	} else {
		if !info.mode.IsRegular() {
			return selected, NotFound.WithCause(nil)
		}
		if directoryURL {
			selected.redirect = -1
		}
	}
	return selected, nil
}
func (a *Assets) serveSelection(w stdhttp.ResponseWriter, r *stdhttp.Request, selection assetSelection, cache HeaderValue) {
	if selection.redirect != 0 {
		location := r.URL.Path
		if selection.redirect > 0 {
			location += "/"
		} else {
			location = strings.TrimSuffix(location, "/")
		}
		// Force origin-form output even for unusual raw requests; never inherit a
		// Host or Scheme from the request for a directory redirect.
		location = "/" + strings.TrimLeft(location, "/")
		target := (&url.URL{Path: location, RawQuery: r.URL.RawQuery}).RequestURI()
		owned := callback.Isolated("HTTP asset redirect", func() error {
			clearResponseRepresentation(w.Header())
			if cache != "" {
				w.Header().Set("Cache-Control", string(cache))
			}
			stdhttp.Redirect(w, r, target, stdhttp.StatusPermanentRedirect)
			return nil
		})
		if owned != nil {
			logRouteFailure(r, "HTTP asset redirect failed", owned)
			panic(stdhttp.ErrAbortHandler)
		}
		return
	}
	response := DownloadResponse(a.config.media(selection.name))
	limits := DefaultEndpointLimits()
	limits.Files = a.config.Limits
	prepared, err := responsePrepare(response, r.Context(), a.Download(AssetPath(selection.name)), limits)
	defer cleanupEndpointResource(r, "asset response", prepared.cleanup())
	if err != nil {
		writeRoutingError(w, r, err)
		return
	}
	prepared.file.cacheControl = cache
	prepared.file.varyAccept = selection.varyAccept
	if err := writePreparedResponse(w, r, prepared, response.kind, response.status, nil); err != nil {
		logRouteFailure(r, "HTTP asset response failed", err)
		panic(stdhttp.ErrAbortHandler)
	}
}

func isMissingAsset(err error) bool {
	if err == nil {
		return false
	}
	var missing bool
	owned := callback.Isolated("HTTP SPA asset error classification", func() error {
		missing = errorgraph.Is(err, NotFound)
		return nil
	})
	return owned == nil && missing
}
