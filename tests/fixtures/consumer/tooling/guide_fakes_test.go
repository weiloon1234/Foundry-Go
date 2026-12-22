package tooling_test

import (
	"context"
	"testing"
	"time"

	"foundry.test/consumer/background"
	"foundry.test/consumer/mailing"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/email/memory"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	appstest "github.com/weiloon1234/Foundry-Go/testkit/application"
	emailtest "github.com/weiloon1234/Foundry-Go/testkit/email"
	httptest "github.com/weiloon1234/Foundry-Go/testkit/http"
	jobstest "github.com/weiloon1234/Foundry-Go/testkit/jobs"
)

// doc-example:begin faked-application
// fakedApplication assembles the application with a recording mail driver and
// the process-local job queue, and runs its HTTP kernel.
func fakedApplication(t testing.TB) (*application.App, *memory.Driver) {
	t.Helper()
	mail := emailtest.New(t, 16)
	settings := application.DefaultSettings()
	settings.HTTP.Server.Address = "127.0.0.1:0"
	settings.Services.Namespace = keyspace.Namespace{Application: "tooling", Environment: "testing"}
	mailer := infrastructure.DefaultMailerSettings()
	mailer.Driver = "recorder"
	sender, err := email.ParseAddress("app@example.test")
	if err != nil {
		t.Fatal(err)
	}
	mailer.Config.From = sender
	settings.Services.Mail.Mailers = infrastructure.Mailers{"default": mailer}
	settings.Services.Jobs.Connections = infrastructure.JobConnections{"default": infrastructure.DefaultJobConnectionSettings()}
	app, err := application.New(settings, application.WithMailDriver("recorder", mail)).
		Jobs(application.Job(background.WelcomeJob, func(application.Services) (jobs.Handler[background.Welcome], error) {
			return func(context.Context, background.Welcome) error { return nil }, nil
		})).
		Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	appstest.RunHTTP(t, app)
	return app, mail
}

// doc-example:end faked-application

func TestSideEffectsOfABuiltApplication(t *testing.T) {
	app, mail := fakedApplication(t)
	user, err := model.NewIDAt[models.User](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	from, err := email.ParseAddress("sender@example.test")
	if err != nil {
		t.Fatal(err)
	}
	recipient, err := email.ParseAddress("recipient@example.test")
	if err != nil {
		t.Fatal(err)
	}
	// doc-example:begin faked-assertions
	connection, err := app.Resources().Jobs.Default()
	if err != nil {
		t.Fatal(err)
	}
	// A request to the application would dispatch this.
	if _, err := background.DispatchWelcome(t.Context(), connection, user); err != nil {
		t.Fatal(err)
	}
	jobstest.AssertPushed(t, connection.Dispatcher(), background.WelcomeJob, connection.DefaultQueue(), func(job background.Welcome) bool {
		return job.UserID == user
	})

	mailer, err := app.Resources().Mailer()
	if err != nil {
		t.Fatal(err)
	}
	sender, err := mailing.NewSender(mailer, from)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Send(t.Context(), mailing.Welcome{Recipient: recipient, Name: "Ada"}); err != nil {
		t.Fatal(err)
	}
	emailtest.AssertRecipientCount(t, mail, recipient, 1)
	// doc-example:end faked-assertions
}

// doc-example:begin acting-on-application
// actingClient runs app and returns a client holding a real access token, without
// a login request. tokens is the token service the application's guard uses.
func actingClient(t testing.TB, app *application.App, tokens *token.Tokens[models.User, model.ID[models.User]], proof auth.Proof[models.User, model.ID[models.User]]) *httptest.Client {
	t.Helper()
	client := httptest.Connect(t, appstest.RunHTTP(t, app))
	return httptest.ActingAsToken(t, client, tokens, proof, token.IssueOptions[models.User]{Name: "test"})
}

// doc-example:end acting-on-application
