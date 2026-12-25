package testkit

import (
	"context"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// HelperProcess prepares a command that starts this test program again and runs
// only the given top-level test in it, for a test that needs a second process: a
// console command, a signal or a crash. The process inherits the environment, and
// environment adds NAME=value entries. The caller sets the streams and starts it.
//
// An ordinary "go test" runs the helper test as well, so it has to return at once
// unless the variable that this call sets is present:
//
//	func TestConsoleProcess(t *testing.T) {
//		if os.Getenv("CONSOLE_PROCESS") == "" {
//			return
//		}
//		os.Args = []string{os.Args[0], "greet", "--name", "Ada"} // replaces the flags of the test program
//		os.Exit(int(console.Main(app, commands...)))
//	}
//
// The command ends when ctx ends.
// Example: output, err := testkit.HelperProcess(t, t.Context(), TestConsoleProcess, "CONSOLE_PROCESS=1").CombinedOutput().
func HelperProcess(t testing.TB, ctx context.Context, test func(*testing.T), environment ...string) *exec.Cmd {
	t.Helper()
	// "example.test/app/console_test.TestConsoleProcess": a closure or a method has
	// further parts. No test has their name, and a run without tests passes.
	symbol := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
	_, name, _ := strings.Cut(symbol[strings.LastIndexByte(symbol, '/')+1:], ".")
	if !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, ".[") {
		t.Fatalf("helper process needs a top-level test function, got %q", symbol)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test program: %v", err)
	}
	command := exec.CommandContext(ctx, executable, "-test.run=^"+name+"$")
	// With -race a program waits one second when it ends, and tests start many of
	// them. 100 ms still find most late accesses, and a race during the run is
	// reported at once.
	command.Env = append(os.Environ(), "GORACE="+strings.TrimSpace("atexit_sleep_ms=100 "+os.Getenv("GORACE")))
	command.Env = append(command.Env, environment...)
	return command
}
