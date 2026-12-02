package devicesocket

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Export builds the worker surface with its typed status operation. Both the
// complete client and the workers projection include the raw route inventory.
func Export(ctx context.Context, dir string) error {
	reg, err := Registration(func(context.Context, Socket) error { return nil }, h.Use(h.SecurityHeaders(h.DefaultSecurityHeadersConfig())))
	if err != nil {
		return err
	}
	statusRoute := h.DefineRoute(h.RouteSpec{ID: "workers.status", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/status"))
	status := h.DefineEndpoint(statusRoute, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	router, err := h.NewRouter(reg, status.Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
		return h.NoContent{}, nil
	}))
	if err != nil {
		return err
	}
	source, err := manifest.Build(ctx, manifest.Sources{HTTP: router})
	if err != nil {
		return err
	}
	_, err = typescript.Generate(ctx, source, typescript.Options{Dir: dir, Prefix: "worker", OpenAPI: openapi.Options{Title: "Workers", APIVersion: "1"}, Surfaces: []typescript.Surface{{Name: "workers", Routes: []h.RouteID{"workers"}}}})
	return err
}
