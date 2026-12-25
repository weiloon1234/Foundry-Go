//go:build unix

package devserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

func configureProcess(cmd *exec.Cmd) func() {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return func() {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			// The group remains ours after every leader exit. WaitDelay bounds
			// waiting for the leader and inherited pipes, not descendant lifetimes.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}

// isTerminal reports a character device such as the controlling terminal. A
// child runs outside the foreground process group, so reading the terminal would
// stop its whole group with SIGTTIN.
func isTerminal(input *os.File) bool {
	info, err := input.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// catchBrokenPipe makes a write to a closed output pipe return an error. By
// default SIGPIPE ends this process at once and leaves the child process groups
// running with their ports.
func catchBrokenPipe() func() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGPIPE)
	return func() { signal.Stop(signals) }
}

func notifyHangup(ctx context.Context) (context.Context, context.CancelFunc) {
	if !signal.Ignored(syscall.SIGHUP) {
		return signal.NotifyContext(ctx, syscall.SIGHUP)
	}
	return ctx, func() {}
}
