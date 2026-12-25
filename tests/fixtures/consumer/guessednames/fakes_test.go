package guessednames

import (
	"context"
	"testing"
	"time"

	"foundry.test/consumer/background"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"github.com/weiloon1234/Foundry-Go/testkit/dbassert"
	httptest "github.com/weiloon1234/Foundry-Go/testkit/http"
	jobstest "github.com/weiloon1234/Foundry-Go/testkit/jobs"
)

type actor struct {
	tokens *token.Tokens[models.User, model.ID[models.User]]
	proof  auth.Proof[models.User, model.ID[models.User]]
	user   models.User
}

// fakes only compiles the calls; testkit's own tests and the tooling fixture run them.
func fakes(t *testing.T, client *httptest.Client, ada actor, connection *jobs.Connection, db database.Executor, clock *testkit.Clock) {
	tokens, proof, user := ada.tokens, ada.proof, ada.user
	// doc-example:begin guessed-fakes
	// actingAs, testkit.ActingAs; ActingAsSession for a session guard
	client = httptest.ActingAsToken(t, client, tokens, proof, token.IssueOptions[models.User]{Name: "test"})
	// Queue::fake, assertPushed, testkit.FakeQueue: without a worker the job stays queued
	jobstest.AssertPushed(t, connection.Dispatcher(), background.WelcomeJob, connection.DefaultQueue(), func(job background.Welcome) bool {
		return job.UserID == user.ID
	})
	// assertDatabaseHas
	dbassert.AssertExists(t, t.Context(), db, func(ctx context.Context, db database.Executor) (bool, error) {
		return orm.Exists(ctx, db, models.Users.Query().Where(orm.Eq(models.Users.Email, user.Email)))
	})
	// travel, travelTo: a testkit.Clock passed with application.WithClock
	clock.Advance(24 * time.Hour)
	// doc-example:end guessed-fakes
	_ = client
}

var _ = fakes
