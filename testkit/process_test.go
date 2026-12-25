package testkit_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestHelperProcessRunsOnlyTheNamedTest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	command := testkit.HelperProcess(t, ctx, TestHelperProcessChild, "FOUNDRY_HELPER_PROCESS=hello")
	output, err := command.CombinedOutput()
	if err == nil || command.ProcessState.ExitCode() != 7 || string(output) != "hello from the helper\n" {
		t.Fatalf("helper process: %v, output %q", err, output)
	}
}

func TestHelperProcessChild(t *testing.T) {
	greeting := os.Getenv("FOUNDRY_HELPER_PROCESS")
	if greeting == "" {
		return
	}
	fmt.Println(greeting, "from the helper")
	os.Exit(7)
}

type helperMethods struct{}

func (helperMethods) TestMethod(*testing.T) {}

// A test program that matches no test passes, so a function without a test of its
// name would look like a process that did its work.
func TestHelperProcessRefusesAFunctionThatNoTestIsNamedAfter(t *testing.T) {
	for name, test := range map[string]func(*testing.T){
		"closure":  func(*testing.T) {},
		"method":   helperMethods{}.TestMethod,
		"function": notATest,
	} {
		t.Run(name, func(t *testing.T) {
			message := failure(t, func(t testing.TB) { testkit.HelperProcess(t, t.Context(), test) })
			if !strings.HasPrefix(message, "helper process needs a top-level test function, got ") {
				t.Fatal("accepted", message)
			}
		})
	}
}

func notATest(*testing.T) {}
