package background_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"foundry.test/consumer/background"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
)

type trackedMails struct {
	send   func() error
	failed map[model.ID[models.User]]int
}

func (m trackedMails) SendWelcome(context.Context, model.ID[models.User]) error { return m.send() }

func (m trackedMails) MarkFailed(_ context.Context, id model.ID[models.User]) error {
	m.failed[id]++
	return nil
}

// The first two cases end the job without a chance for its handler to mark the
// mail: one before the last attempt, one with a panic in every attempt.
func TestWelcomeMailIsMarkedWhenItsJobFailedForGood(t *testing.T) {
	for name, test := range map[string]struct {
		send     func() error
		attempts int
		marked   int
	}{
		"permanent error": {func() error { return jobs.Permanent(errors.New("address refused")) }, 1, 1},
		"panic":           {func() error { panic("template is broken") }, 5, 1},
		"success":         {func() error { return nil }, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				attempts := 0
				mails := trackedMails{failed: make(map[model.ID[models.User]]int), send: func() error { attempts++; return test.send() }}
				settings := application.DefaultSettings()
				settings.HTTP.Enabled = false
				connection := infrastructure.DefaultJobConnectionSettings()
				connection.Driver = infrastructure.SyncJobs
				settings.Services.Jobs.Connections = infrastructure.JobConnections{"default": connection}
				app, err := background.ConfigureTrackedWelcome(application.New(settings), "default", mails).Build(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := app.Shutdown(context.Background()); err != nil {
						t.Error(err)
					}
				})
				if err := app.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				selected, err := app.Resources().Jobs.Connection("default")
				if err != nil {
					t.Fatal(err)
				}
				user, err := model.NewIDAt[models.User](time.Now())
				if err != nil {
					t.Fatal(err)
				}
				welcome, err := background.TrackedWelcome(t.Context(), user)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := welcome.Dispatch(t.Context(), selected.Dispatcher()); err != nil {
					t.Fatal(err)
				}
				// The sync driver runs a retry when its delay is over.
				for range background.WelcomeJob.Policy().Attempts {
					time.Sleep(10 * time.Minute)
					if _, err := selected.Dispatcher().RunPending(t.Context(), "communications"); err != nil {
						t.Fatal(err)
					}
				}
				if attempts != test.attempts || mails.failed[user] != test.marked {
					t.Fatalf("%d attempts and marked %d times, want %d and %d", attempts, mails.failed[user], test.attempts, test.marked)
				}
			})
		})
	}
}
