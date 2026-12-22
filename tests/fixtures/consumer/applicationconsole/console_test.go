package applicationconsole_test

import (
	"bytes"
	"strings"
	"testing"

	"foundry.test/consumer/applicationconsole"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/console"
)

func TestConsumerConsoleParsesBeforeLoading(t *testing.T) {
	commands, err := console.New(t.TempDir(), applicationconsole.Application(), applicationconsole.Commands()...)
	if err != nil {
		t.Fatal(err)
	}
	run := func(input string, args ...string) (string, error) {
		var out, diagnostics bytes.Buffer
		err := commands.Run(t.Context(), args, cli.Streams{In: strings.NewReader(input), Out: &out, Err: &diagnostics})
		return out.String(), err
	}
	for _, name := range []string{"greet", "database:ping", "password:check-input", "setup", "migrate"} {
		if out, err := run("", "help", name); cli.Status(err) != cli.Success || out == "" {
			t.Fatalf("help %s: %v", name, err)
		}
	}
	for _, args := range [][]string{{"greet"}, {"database:ping"}, {"database:ping", "--database", "primary", "--times", "0"}} {
		if out, err := run("", args...); cli.Status(err) != cli.InvalidUsage || out != "" {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if out, err := run("", "greet", "--name", "Ada"); err != nil || out != "{\"message\":\"Welcome, Ada\"}\n" {
		t.Fatalf("greet = %q, %v", out, err)
	}
	if out, err := run("long-enough-password\n", "password:check-input"); err != nil || out != "{\"ok\":true}\n" {
		t.Fatalf("password:check-input = %q, %v", out, err)
	}
	if _, err := run("", "database:ping", "--database", "unknown"); err == nil {
		t.Fatal("unconfigured database accepted")
	}
}
