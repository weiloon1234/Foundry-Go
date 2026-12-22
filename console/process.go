package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type childFailure struct{ code cli.ExitCode }

// Error reports the failed development tool's exit code.
func (e *childFailure) Error() string {
	return fmt.Sprintf("development command failed (exit %d)", e.code)
}

func startChild(ctx context.Context, dir, executable string, args, env []string, streams cli.Streams) (func() error, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, streams.In, streams.Out, streams.Err
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.WaitDelay = 5 * time.Second
	finish := configureProcess(cmd)
	if err := cmd.Start(); err != nil {
		return nil, safeerror.WrapFault(fault.Missing, "cannot start "+filepath.Base(executable)+"; check that it is installed and the project directory exists", err)
	}
	return func() error {
		err := cmd.Wait()
		finish(ctx.Err() != nil)
		return err
	}, nil
}

func runChild(ctx context.Context, dir, executable string, args []string, streams cli.Streams) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	wait, err := startChild(ctx, dir, executable, args, nil, streams)
	if err != nil {
		return err
	}
	err = wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return &childFailure{code: cli.ExitCode(exit.ExitCode())}
	}
	return safeerror.WrapFault(fault.Internal, "development command did not complete", err)
}

// Report writes err once and returns the process exit code, like cli.Report, and
// keeps the exit code of a failed development tool. Main already calls it.
//
// Example: os.Exit(int(console.Report(os.Stderr, commands.Run(ctx, args, streams))))
func Report(output io.Writer, err error) cli.ExitCode {
	var child *childFailure
	if errors.As(err, &child) {
		if _, writeErr := fmt.Fprintln(output, child.Error()); writeErr != nil {
			return cli.Failure
		}
		return child.code
	}
	return cli.Report(output, err)
}
