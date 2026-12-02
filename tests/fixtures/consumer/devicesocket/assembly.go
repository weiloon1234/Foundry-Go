package devicesocket

import (
	"context"
	"net/netip"

	"github.com/weiloon1234/Foundry-Go/application"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
)

// Build installs the worker endpoint behind the application's trusted edge.
func Build(ctx context.Context, settings application.Settings, proxy h.TrustedProxyConfig, limiter ratelimit.Limiter[netip.Addr], workers *Workers) (*application.App, error) {
	// doc-example:begin plain-assembly
	builder := application.New(settings).Use(h.TrustedProxy(proxy))
	builder.HTTP(func(application.Services) ([]h.RouteRegistration, error) {
		host := h.PublicURLs(h.PublicURLConfig{AllowedOrigins: []h.Origin{"https://workers.example.test"}})
		edge := h.Use(host, h.RateLimitByIP(limiter))
		reg, err := Registration(workers, edge)
		if err != nil {
			return nil, err
		}
		return []h.RouteRegistration{reg, workers.challengeRoute(edge), statusRoute(edge)}, nil
	})
	return builder.Build(ctx)
	// doc-example:end plain-assembly
}
