package compilefail

import (
	"context"

	"foundry.test/consumer/applicationconsole"
	"foundry.test/consumer/bootstrap"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/console"
)

func invalid() {
	_ = console.Configured("other", "Wrong arguments", console.Arguments[applicationconsole.GreetArgs]{},
		func(context.Context, bootstrap.Settings, applicationconsole.PingArgs, cli.Streams) error { return nil })
}
