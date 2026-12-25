//go:build darwin || linux

package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
)

func TestMainHelper(t *testing.T) {
	command := os.Getenv("CONSOLE_MAIN_TEST")
	if command == "" {
		return
	}
	os.Args = []string{os.Args[0], command}
	interrupted := func(name cli.Name, result func(context.Context) error) Command[testSettings] {
		return Standalone[testSettings](name, "End after an interrupt", emptyFlags(), func(ctx context.Context, _ noArgs, _ cli.Streams) error {
			if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
				return err
			}
			<-ctx.Done()
			return result(ctx)
		})
	}
	os.Exit(int(Main(testApplication(),
		interrupted("test:complete", func(context.Context) error { return nil }),
		interrupted("test:stop", func(ctx context.Context) error { return ctx.Err() }),
		interrupted("test:describe", func(ctx context.Context) error { return fmt.Errorf("import stopped at row 7: %w", ctx.Err()) }),
		interrupted("test:fail", func(context.Context) error { return errors.New("report was not saved") }),
	)))
}

func TestMainWritesOnlyWhatFailedBesidesTheInterrupt(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{
		"test:complete": "",
		"test:stop":     "",
		"test:describe": "import stopped at row 7: context canceled\n",
		"test:fail":     "report was not saved\ncontext canceled\n",
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMainHelper$")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "CONSOLE_MAIN_TEST="+command)
			var diagnostics bytes.Buffer
			cmd.Stderr = &diagnostics
			err = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != int(cli.Interrupted) || diagnostics.String() != want {
				t.Fatalf("exit = %v, diagnostics = %q, want %q", err, &diagnostics, want)
			}
		})
	}
}

func TestMainStopsTheServerOnASignal(t *testing.T) {
	for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(signal.String(), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMainHelper$")
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "CONSOLE_MAIN_TEST=serve", "HTTP__SERVER__ADDRESS="+address)
			var out, diagnostics bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diagnostics
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for ready := false; !ready; {
				select {
				case err := <-done:
					t.Fatalf("serve exited early: %v\n%s", err, &diagnostics)
				case <-ctx.Done():
					<-done
					t.Fatal("serve never listened")
				case <-tick.C:
					connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
					if err == nil {
						_ = connection.Close()
						ready = true
					}
				}
			}
			if err := cmd.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			err = <-done
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 130 || strings.Contains(diagnostics.String(), "context canceled") {
				t.Fatalf("signal exit = %v, want 130 without an error\n%s", err, &diagnostics)
			}
		})
	}
}
