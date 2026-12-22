package console

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

func TestSelectedDatabaseRunsCommandsAndSeeders(t *testing.T) {
	connection := infrastructure.DefaultConnectionSettings()
	connection.Primary = infrastructure.PostgreSQLSettingsFromConfig(pgtest.Config(t))
	app := testApplication()
	app.Seeders = testSeeders
	app = withConnections(app, func(s *testSettings) {
		s.App.Services.Database.Connections = infrastructure.DatabaseConnections{"primary": connection}
		s.App.Features.Auth.Tokens.Enabled = true
		s.App.Features.Auth.Tokens.Database = "primary"
	})
	command := Database("fixture:one", "Select one", Arguments[noArgs]{}, func(selected Selected[testSettings]) (cli.Handler[noArgs], error) {
		if selected.Connection != "primary" || selected.Resolver == nil {
			t.Error("incomplete selection")
		}
		return func(ctx context.Context, _ noArgs, streams cli.Streams) error {
			var one int
			if err := database.ScanOne(ctx, selected.Database, "SELECT 1", nil, &one); err != nil {
				return err
			}
			_, err := io.WriteString(streams.Out, strings.Repeat("x", one))
			return err
		}, nil
	}, DatabaseOptions[testSettings]{Identity: true})
	c := newTestConsole(t, t.TempDir(), app, command)
	out, _, err := execute(t, c, "fixture:one", "--database", "primary")
	if err != nil || out != "x" {
		t.Fatalf("selected command = %q, %v", out, err)
	}
	out, _, err = execute(t, c, "db:seed", "--database", "primary", "--id", "fixture.reference")
	if err != nil || !strings.Contains(out, "fixture.reference") {
		t.Fatalf("db:seed = %q, %v", out, err)
	}
}
