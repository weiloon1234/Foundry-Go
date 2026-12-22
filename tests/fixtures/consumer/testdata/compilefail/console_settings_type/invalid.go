package compilefail

import (
	"context"

	"foundry.test/consumer/applicationconsole"
	"foundry.test/consumer/startupconfig"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/console"
)

func invalid() {
	command := console.Configured("other", "Wrong settings", console.Arguments[applicationconsole.GreetArgs]{},
		func(context.Context, startupconfig.Settings, applicationconsole.GreetArgs, cli.Streams) error {
			return nil
		})
	_, _ = console.New(".", applicationconsole.Application(), command)
}
