package background

import (
	"context"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
)

// doc-example:begin job-failed-for-good
var WelcomeFailedJob = jobs.Define[Welcome]("members.welcome-failed", 1, jobs.DefaultPolicy("communications"))

type WelcomeMails interface {
	WelcomeSender
	// MarkFailed updates only a mail whose status is still pending.
	MarkFailed(context.Context, model.ID[models.User]) error
}

func ConfigureTrackedWelcome(builder *application.Builder, connection jobs.ConnectionName, mails WelcomeMails) *application.Builder {
	return ConfigureWelcome(builder, connection, mails).Jobs(application.Job(WelcomeFailedJob, func(application.Services) (jobs.Handler[Welcome], error) {
		return func(ctx context.Context, payload Welcome) error {
			return mails.MarkFailed(ctx, payload.UserID)
		}, nil
	}).On(connection))
}

func TrackedWelcome(ctx context.Context, id model.ID[models.User]) (jobs.Workflow, error) {
	send, err := WelcomeJob.Capture(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
	if err != nil {
		return jobs.Workflow{}, err
	}
	failed, err := WelcomeFailedJob.Capture(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
	if err != nil {
		return jobs.Workflow{}, err
	}
	chain, err := jobs.NewChain(send.Step())
	if err != nil {
		return jobs.Workflow{}, err
	}
	return chain.WithCatch(failed.Step())
}

func (p *WelcomeProducer) EnqueueTracked(ctx context.Context, tx *database.Tx, id model.ID[models.User]) error {
	welcome, err := TrackedWelcome(ctx, id)
	if err != nil {
		return err
	}
	_, err = welcome.Enqueue(ctx, tx, p.outbox)
	return err
}

// doc-example:end job-failed-for-good
