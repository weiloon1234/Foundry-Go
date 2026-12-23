package tooling_test

import (
	"io"
	"strings"
	"testing"

	"foundry.test/consumer/tooling"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
)

func TestServiceCommandAnswersWithoutStarting(t *testing.T) {
	settings := application.DefaultSettings()
	settings.HTTP.Enabled = false
	settings.Worker.Enabled = true
	settings.Worker.Connection = "background"
	settings.Services.Jobs.Connections = infrastructure.JobConnections{"default": infrastructure.DefaultJobConnectionSettings(), "background": infrastructure.DefaultJobConnectionSettings()}
	declaration, err := tooling.QueueWorkDeclaration(settings)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := cli.New(declaration)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(connection string) (string, error) {
		invocation, err := registry.Parse([]string{cli.CheckStart, "queue:work", "--connection", connection}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err = invocation.Run(t.Context(), nil, cli.Streams{In: strings.NewReader(""), Out: &out, Err: io.Discard})
		return out.String(), err
	}
	// The test ends by itself only because the worker does not start.
	if answer, err := ask("background"); err != nil || answer != "{\"can_start\":true}\n" {
		t.Fatalf("answer %q: %v", answer, err)
	}
	if answer, err := ask("other"); err == nil || !strings.HasPrefix(answer, `{"can_start":false,`) {
		t.Fatalf("answer %q: %v", answer, err)
	}
}
