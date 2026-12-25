package application_test

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// The publisher owns its transaction. An empty poll selects the schema for this transaction
// and asks for due rows, without a savepoint and without reading or restoring the path.
func TestIdleOutboxPollRunsTwoStatementsInItsTransaction(t *testing.T) {
	scope := pgtest.Isolate(t)
	registry, err := migrate.New(outbox.Migrations()...)
	if err != nil {
		t.Fatal(err)
	}
	config := migrate.DefaultPostgresConfig()
	config.Schema, config.SearchPath = scope.Schema(), scope.Schema()
	runner, err := migrate.NewPostgres(scope.Open(t), registry, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := settings()
	s.HTTP.Enabled = false
	s.Services.Namespace.Application = "poll-" + strings.ToLower(rand.Text())
	connection := infrastructure.DefaultConnectionSettings()
	connection.Primary = infrastructure.PostgreSQLSettingsFromConfig(pgtest.Config(t))
	s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": connection}
	s.Features.Outbox.Enabled = true
	s.Features.Outbox.Schema = scope.Schema()
	s.Features.Outbox.PollInterval = 5 * time.Millisecond

	const polls = 3
	var mu sync.Mutex
	var statements []string
	enough := make(chan struct{})
	observe := func(_ context.Context, event database.QueryEvent) {
		mu.Lock()
		defer mu.Unlock()
		if len(statements) < 2*polls {
			if statements = append(statements, event.Statement); len(statements) == 2*polls {
				close(enough)
			}
		}
	}
	route := publisher.Route{Kind: "event", Destination: "nowhere", Publish: func(context.Context, publisher.Message) error {
		return errors.New("the table is empty")
	}}
	app, err := application.New(s, quiet(), application.WithQueryObserver(observe)).Features(func(application.Services) (application.FeatureDeclarations, error) {
		return application.FeatureDeclarations{Outbox: []publisher.Route{route}}, nil
	}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	// Without a kernel list the publisher runs in every process, also in a command.
	if err := app.RunCLI(ctx, func(ctx context.Context) error {
		select {
		case <-enough:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}); err != nil {
		t.Fatal("the publisher did not poll", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for poll := range slices.Chunk(statements, 2) {
		if !strings.HasPrefix(poll[0], "SET LOCAL search_path") || !strings.Contains(poll[1], "SKIP LOCKED") {
			t.Fatal("an empty poll does more than it needs", statements)
		}
	}
}
