package job_one

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/jobs"
)

type Payload struct {
	Order    string `json:"order"`
	Attempts int    `json:"attempts"`
}

var Send = jobs.Define[Payload]("probe.send", 1, jobs.DefaultPolicy("default"))

func Declaration() (jobs.Declaration, error) {
	return Send.Declare(func(context.Context, Payload) error { return nil })
}

func Dispatch(ctx context.Context, dispatcher *jobs.Dispatcher, input Payload) error {
	_, err := Send.Dispatch(ctx, dispatcher, input, jobs.Options[Payload]{})
	return err
}
