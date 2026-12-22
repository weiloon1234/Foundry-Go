//go:build darwin || linux

package console

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestMainHelper(t *testing.T) {
	if os.Getenv("CONSOLE_MAIN_TEST") != "1" {
		return
	}
	os.Args = []string{os.Args[0], "serve"}
	os.Exit(int(Main(testApplication())))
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
			cmd.Env = append(os.Environ(), "CONSOLE_MAIN_TEST=1", "HTTP__SERVER__ADDRESS="+address)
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
			if !errors.As(err, &exit) || exit.ExitCode() != 130 {
				t.Fatalf("signal exit = %v, want 130\n%s", err, &diagnostics)
			}
		})
	}
}
