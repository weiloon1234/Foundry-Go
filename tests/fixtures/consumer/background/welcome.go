// Package background demonstrates framework-owned jobs with domain-only payloads
// and services. It is a consumer contract fixture, not a starter application.
package background

import (
	"context"
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/model"
)

// doc-example:begin job-payload
type Welcome struct {
	UserID model.ID[models.User] `json:"user_id"`
}

// doc-example:end job-payload
type RemoveExport struct {
	Name string `json:"name"`
}

// doc-example:begin job-definition
var WelcomeJob = jobs.Define[Welcome]("members.welcome", 1, jobs.DefaultPolicy("communications"))

// doc-example:end job-definition

// doc-example:begin welcome-sender
type WelcomeSender interface {
	SendWelcome(context.Context, model.ID[models.User]) error
}

// doc-example:end welcome-sender

func WelcomeDeclaration(sender WelcomeSender) (jobs.Declaration, error) {
	return WelcomeJob.Declare(func(ctx context.Context, payload Welcome) error { return sender.SendWelcome(ctx, payload.UserID) })
}

// doc-example:begin dispatch-job
func DispatchWelcome(ctx context.Context, connection *jobs.Connection, id model.ID[models.User]) (jobs.Receipt[Welcome], error) {
	welcome, err := WelcomeJob.On(connection)
	if err != nil {
		return jobs.Receipt[Welcome]{}, err
	}
	return welcome.Dispatch(ctx, Welcome{UserID: id}, jobs.Options[Welcome]{})
}

// doc-example:end dispatch-job
