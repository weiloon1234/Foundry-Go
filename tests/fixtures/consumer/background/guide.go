package background

import (
	"context"
	"errors"
	"time"

	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/lease"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// doc-example:begin configured-job
func ConfigureWelcome(builder *application.Builder, connection jobs.ConnectionName, sender WelcomeSender) *application.Builder {
	return builder.Jobs(application.Job(WelcomeJob, func(application.Services) (jobs.Handler[Welcome], error) {
		return func(ctx context.Context, payload Welcome) error {
			return sender.SendWelcome(ctx, payload.UserID)
		}, nil
	}).On(connection))
}

// doc-example:end configured-job

// doc-example:begin overlap-job
var WelcomeLock = lease.Define("members.welcome", keyspace.TextKeys[model.ID[models.User]]())

func ConfigureWelcomeWithoutOverlap(builder *application.Builder, connection jobs.ConnectionName, sender WelcomeSender) *application.Builder {
	return builder.Jobs(application.JobWith(WelcomeJob, func(services application.Services) (jobs.Handler[Welcome], jobs.HandlerOptions[Welcome], error) {
		manager, err := services.Leases()
		if err != nil {
			return nil, jobs.HandlerOptions[Welcome]{}, err
		}
		locks, err := WelcomeLock.Bind(manager)
		if err != nil {
			return nil, jobs.HandlerOptions[Welcome]{}, err
		}
		send := func(ctx context.Context, payload Welcome) error { return sender.SendWelcome(ctx, payload.UserID) }
		member := func(payload Welcome) model.ID[models.User] { return payload.UserID }
		overlap := jobs.OverlapOptions{TTL: 30 * time.Second, Delay: 10 * time.Second}
		return send, jobs.HandlerOptions[Welcome]{Overlap: jobs.WithoutOverlapping(locks, member, overlap)}, nil
	}).On(connection))
}

// doc-example:end overlap-job

// doc-example:begin follow-up-job
func DispatchInOrder(ctx context.Context, dispatcher *jobs.Dispatcher, first, second jobs.Pending[Welcome]) (jobs.WorkflowReceipt, error) {
	chain, err := WelcomeChain(first, second)
	if err != nil {
		return jobs.WorkflowReceipt{}, err
	}
	return chain.Dispatch(ctx, dispatcher)
}

// doc-example:end follow-up-job

// doc-example:begin follow-up-job-once
// Import creates the member that Welcome needs.
type Import struct {
	Email string `json:"email"`
}

var ImportJob = jobs.Define[Import]("members.import", 1, jobs.DefaultPolicy("communications"))

type MemberImporter interface {
	ImportMember(context.Context, string) (model.ID[models.User], error)
}

func ImportThenWelcome(members MemberImporter, connection *jobs.Connection) (jobs.Handler[Import], error) {
	welcome, err := WelcomeJob.On(connection)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, payload Import) error {
		id, err := members.ImportMember(ctx, payload.Email)
		if err != nil {
			return err
		}
		run, ok := ImportJob.CurrentID(ctx)
		if !ok {
			return errors.New("import runs only as a job")
		}
		key, err := jobs.NewUniqueKey[Welcome](run.String())
		if err != nil {
			return err
		}
		once := jobs.Unique[Welcome]{Key: key, For: 24 * time.Hour}
		_, err = welcome.Dispatch(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{Unique: once})
		if errors.Is(err, jobs.ErrNotUnique) {
			return nil // An earlier attempt of this job has dispatched it.
		}
		return err
	}, nil
}

// doc-example:end follow-up-job-once

// doc-example:begin enqueue-job
type WelcomeProducer struct{ outbox *jobs.Outbox }

func NewWelcomeProducer(services application.Services, connection jobs.ConnectionName) (*WelcomeProducer, error) {
	producer, err := services.JobOutbox(connection)
	if err != nil {
		return nil, err
	}
	return &WelcomeProducer{outbox: producer}, nil
}

func (p *WelcomeProducer) Enqueue(ctx context.Context, tx *database.Tx, id model.ID[models.User]) (outbox.ID[Welcome], error) {
	return WelcomeJob.Enqueue(ctx, tx, p.outbox, Welcome{UserID: id}, jobs.Options[Welcome]{})
}

// doc-example:end enqueue-job

// doc-example:begin calendar-job
func WelcomeSchedule(services application.Services, dispatcher *jobs.Dispatcher, recipient model.ID[models.User]) (schedule.Declaration, error) {
	handler, err := schedule.JobTarget(dispatcher, WelcomeJob, func(context.Context, schedule.Invocation) (Welcome, error) {
		return Welcome{UserID: recipient}, nil
	})
	if err != nil {
		return schedule.Declaration{}, err
	}
	declaration, err := services.Calendar().DailyAt("members.daily-welcome", "09:00", handler)
	if err != nil {
		return schedule.Declaration{}, err
	}
	options := declaration.Options()
	options.WithoutOverlap = true
	options.Timeout = time.Minute
	return declaration.With(options)
}

// doc-example:end calendar-job
