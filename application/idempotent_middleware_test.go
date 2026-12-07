package application_test

import (
	"context"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
)

func TestConfiguredIdempotentMiddleware(t *testing.T) {
	for _, name := range []string{"without_locale", "with_locale"} {
		t.Run(name, func(t *testing.T) {
			s := settings()
			s.HTTP.StatementDetector.Enabled = true
			s.Features.Locales.Enabled = name == "with_locale"
			s.Features.Idempotency.Enabled, s.Features.Idempotency.Database = true, "default"
			connection := infrastructure.DefaultConnectionSettings()
			connection.Primary.Host, connection.Primary.Database, connection.Primary.User = "127.0.0.1", "declaration", "declaration"
			connection.Read, connection.ReadEnabled, connection.StickyReadWindow = connection.Primary, true, time.Second
			s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": connection}
			routes := func(services application.Services) ([]http.RouteRegistration, error) {
				store, err := services.Idempotency()
				if err != nil {
					return nil, err
				}
				type input = http.Input[http.NoPath, http.NoQuery, http.NoBody]
				route := http.DefineRoute(http.RouteSpec{ID: "submit", Method: http.POST, Access: http.Public}, http.StaticPath("/submit"))
				ep := http.DefineEndpoint(route, http.EmptyQuery(), http.EmptyBody(), http.EmptyResponse(204))
				op := http.Idempotent(ep, store, idempotency.Definition{ID: "jobs.submit", Version: 1}).Handle(
					func(context.Context, input) (idempotency.Scope, error) {
						t.Error("assembly executed idempotency scope")
						return idempotency.Scope{}, nil
					}, func(context.Context, *database.Tx, input) (http.NoContent, error) {
						t.Error("assembly executed business handler")
						return http.NoContent{}, nil
					})
				return []http.RouteRegistration{op}, nil
			}
			app, err := application.New(s, quiet()).HTTP(routes).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stop(t, app) })
			// Build assembles the configured global chain before the database boots.
			if _, err := foundation.Resolve(app.Services(), application.HTTPKey); err != nil {
				t.Fatal(err)
			}
		})
	}
}
