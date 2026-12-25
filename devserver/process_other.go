//go:build !unix

package devserver

import (
	"context"
	"os"
	"os/exec"
)

func configureProcess(*exec.Cmd) func() {
	return func() {}
}

// Children share the terminal's process group here, so they may read it.
func isTerminal(*os.File) bool { return false }

func catchBrokenPipe() func() { return func() {} }

func notifyHangup(ctx context.Context) (context.Context, context.CancelFunc) {
	return ctx, func() {}
}
