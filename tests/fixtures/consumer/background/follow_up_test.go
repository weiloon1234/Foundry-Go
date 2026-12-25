package background_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/background"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/inline"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
)

// newMember returns another member at each attempt, so the payload of the follow-up
// job changes between attempts.
type newMember struct{}

func (newMember) ImportMember(context.Context, string) (model.ID[models.User], error) {
	return model.NewIDAt[models.User](time.Now())
}

func TestFollowUpJobRunsOnceWhenItsParentIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend, err := inline.New(memory.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		defer backend.Close()
		var connection *jobs.Connection
		failures := 1
		parent, err := background.ImportJob.DeclareWith(func(ctx context.Context, payload background.Import) error {
			handler, err := background.ImportThenWelcome(newMember{}, connection)
			if err != nil {
				return err
			}
			return handler(ctx, payload)
		}, jobs.HandlerOptions[background.Import]{Middleware: []jobs.Middleware[background.Import]{{After: func(context.Context, background.Import) error {
			if failures--; failures >= 0 {
				return errors.New("the attempt ends after the dispatch")
			}
			return nil
		}}}})
		if err != nil {
			t.Fatal(err)
		}
		sender := welcomeSender{calls: make(chan model.ID[models.User], 4)}
		followUp, err := background.WelcomeDeclaration(sender)
		if err != nil {
			t.Fatal(err)
		}
		registry, err := jobs.NewRegistry(parent, followUp)
		if err != nil {
			t.Fatal(err)
		}
		dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "consumer", Environment: "test"}))
		if err != nil {
			t.Fatal(err)
		}
		if connection, err = jobs.NewConnection(dispatcher, "communications"); err != nil {
			t.Fatal(err)
		}
		job, err := background.ImportJob.On(connection)
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := job.Dispatch(t.Context(), background.Import{Email: "member@example.com"}, jobs.Options[background.Import]{})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if _, err := dispatcher.RunPending(t.Context(), "communications"); err != nil {
			t.Fatal(err)
		}
		found, err := job.Inspect(t.Context(), receipt.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if record, ok := found.Get(); !ok || record.State != jobs.Succeeded || failures != -1 {
			t.Fatal("the second attempt did not succeed", record.State, failures)
		}
		if len(sender.calls) != 1 {
			t.Fatal("welcomes sent", len(sender.calls))
		}
	})
}
