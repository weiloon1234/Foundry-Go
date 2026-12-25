package devserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Run starts the development loop:
//  1. Validates options and streams, snapshotting configuration.
//  2. Traps SIGHUP to stop child process groups when the controlling terminal disconnects.
//     On Unix the first line that finds no reader on the pipe behind streams.Err or
//     Options.StatusWriter stops them too, for example after `| head` has exited. Run then
//     returns a fault.Closed error. Any other failed write of a status message is ignored.
//  3. Starts all configured Helpers concurrently in their own process groups.
//  4. Performs initial compilation of Target via `go build -ldflags=-w -o <Binary> <Target>`,
//     inheriting GOFLAGS and adding `-gcflags=all=-dwarf=false` only when GOFLAGS has no compiler flags.
//  5. Starts the server child and each of Options.Commands in their own process groups.
//  6. Enters filesystem watch loop with debounce settling.
//  7. On change: executes OnChange hook, rebuilds binary, and gracefully restarts
//     server child on success while preserving the existing server on build failure.
//  8. On shutdown: drains work, cancels child process groups with SIGTERM, waits up to 5s,
//     and forcefully reaps remaining processes with SIGKILL.
func Run(parent context.Context, opts Options, streams cli.Streams) error {
	if err := streams.Validate(); err != nil {
		return err
	}
	if parent == nil {
		return safeerror.NewFault(fault.Invalid, "devserver requires a context")
	}
	if err := parent.Err(); err != nil {
		return err
	}
	validated, err := opts.Validate()
	if err != nil {
		return err
	}
	opts = validated

	// The children run in their own process groups, so a hangup (the terminal
	// closing) never reaches them: stop them here instead of leaving them to
	// hold their ports. A hangup ignored on purpose (nohup) stays ignored.
	parent, stopHangup := notifyHangup(parent)
	defer stopHangup()

	releasePipe := catchBrokenPipe()
	defer releasePipe()

	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)

	var mu sync.Mutex
	output := func(out io.Writer, name string) *prefixWriter {
		w := newPrefixWriter(&mu, out, "["+name+"] ")
		w.failed = func(err error) {
			if !errorgraph.Is(err, syscall.EPIPE) {
				return
			}
			stop(safeerror.WrapFault(fault.Closed, "the reader of the development output has exited; the server and its helpers were stopped", err))
		}
		return w
	}
	statusWriter := opts.StatusWriter
	if statusWriter == nil {
		statusWriter = streams.Err
	}
	status := output(statusWriter, "dev")

	var helpersWG sync.WaitGroup
	for _, helper := range opts.Helpers {
		out := output(streams.Err, helper.Name)
		dir := helper.Dir
		if dir == "" {
			dir = opts.Root
		}
		wait, err := startChild(ctx, dir, helper.Executable, helper.Args, helper.Env, cli.Streams{In: streams.In, Out: out, Err: out})
		if err != nil {
			stop(err)
			break
		}
		helpersWG.Add(1)
		go func(name string) {
			defer helpersWG.Done()
			_ = wait()
			if ctx.Err() == nil {
				stop(safeerror.NewFault(fault.Closed, "the "+name+" helper exited; see its output above"))
			}
		}(helper.Name)
	}

	server := devServer{
		root:    opts.Root,
		binary:  opts.Binary,
		target:  opts.Target,
		args:    opts.Args,
		env:     opts.Env,
		status:  status,
		output:  output(streams.Err, "server"),
		watcher: newWatcher(opts.Root, opts.Watched),
		opts:    opts,
	}
	for _, command := range opts.Commands {
		server.commands = append(server.commands, output(streams.Err, command.Name))
	}

	if ctx.Err() == nil {
		for _, command := range opts.Commands {
			if command.Banner != "" {
				fmt.Fprintln(status, command.Banner)
			}
		}
		for _, helper := range opts.Helpers {
			if helper.Banner != "" {
				fmt.Fprintln(status, helper.Banner)
			}
		}
		fmt.Fprintln(status, "press Ctrl+C to stop")
		if err := server.run(ctx); err != nil {
			stop(err)
		}
	}

	stop(nil)
	helpersWG.Wait()

	if err := parent.Err(); err != nil {
		return err
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return nil
}

type devServer struct {
	root    string
	binary  string
	target  string
	args    []string
	env     []string
	status  io.Writer
	output  io.Writer
	watcher *watcher
	opts    Options
	// commands holds the output of each opts.Commands entry.
	commands []io.Writer
	current  *runningServer
}

type runningServer struct {
	cancel context.CancelFunc
	done   chan struct{}
	// commands closes one channel for each command process that started.
	commands []chan struct{}
}

func (d *devServer) run(ctx context.Context) error {
	defer d.stop()
	snapshot := d.watcher.snapshot()
	d.rebuild(ctx)
	ticker := time.NewTicker(d.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		next := d.watcher.snapshot()
		if maps.Equal(snapshot, next) {
			continue
		}
		// Let a burst of saves (formatters, generators) settle first.
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(d.opts.SettleInterval):
			}
			settled := d.watcher.snapshot()
			if maps.Equal(next, settled) {
				break
			}
			next = settled
		}
		snapshot = next
		if d.opts.OnChange != nil {
			if err := callback.Isolated("devserver OnChange", d.opts.OnChange); err != nil {
				return err
			}
		}
		fmt.Fprintln(d.status, "change detected; rebuilding")
		d.rebuild(ctx)
	}
}

func (d *devServer) rebuild(ctx context.Context) {
	if err := os.MkdirAll(filepath.Dir(d.binary), 0o755); err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(d.status, "cannot create binary output directory: %s\n", devFailure(err))
		}
		return
	}

	build := d.buildArgs(os.Getenv("GOFLAGS"))
	if err := runChild(ctx, d.root, "go", build, cli.Streams{Out: d.output, Err: d.output}); err != nil {
		if ctx.Err() == nil {
			next := "fix the error and save a watched file to rebuild"
			if d.running() {
				next = "the previous server keeps running"
			}
			fmt.Fprintf(d.status, "build failed: %s; %s\n", devFailure(err), next)
		}
		return
	}
	d.stop()
	children, cancel := context.WithCancel(ctx)
	done, err := d.start(children, "server", d.args, d.output)
	if err != nil {
		cancel()
		if ctx.Err() == nil {
			fmt.Fprintf(d.status, "cannot start the server binary: %s\n", devFailure(err))
		}
		return
	}
	d.current = &runningServer{cancel: cancel, done: done}
	for i, output := range d.commands {
		command := d.opts.Commands[i]
		done, err := d.start(children, command.Name, command.Args, output)
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintf(d.status, "cannot start %s: %s\n", command.Name, devFailure(err))
			}
			continue
		}
		d.current.commands = append(d.current.commands, done)
	}
	fmt.Fprintln(d.status, "server started")
}

// start runs the built binary until ctx ends and reports a stop of its own.
func (d *devServer) start(ctx context.Context, name string, args []string, output io.Writer) (chan struct{}, error) {
	wait, err := startChild(ctx, d.root, d.binary, args, d.env, cli.Streams{Out: output, Err: output})
	if err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = wait()
		if ctx.Err() == nil {
			fmt.Fprintf(d.status, "%s stopped; fix the error above and save a watched file to restart\n", name)
		}
	}()
	return done, nil
}

func (d *devServer) buildArgs(goFlags string) []string {
	build := []string{"build"}
	compilerFlags := false
	for _, flag := range strings.Fields(goFlags) {
		// GOFLAGS may quote an entry whose value holds spaces; the name follows the quote.
		name, _, _ := strings.Cut(strings.TrimLeft(flag, `'"`), "=")
		if name == "-gcflags" || name == "--gcflags" {
			compilerFlags = true
			break
		}
	}
	if !compilerFlags {
		build = append(build, "-gcflags=all=-dwarf=false")
	}
	return append(build, "-ldflags=-w", "-o", d.binary, d.target)
}

func (d *devServer) running() bool {
	if d.current == nil {
		return false
	}
	select {
	case <-d.current.done:
		return false
	default:
		return true
	}
}

func (d *devServer) stop() {
	if d.current == nil {
		return
	}
	d.current.cancel()
	<-d.current.done
	for _, done := range d.current.commands {
		<-done
	}
	d.current = nil
}

func devFailure(err error) string {
	message := err.Error()
	if cause := errors.Unwrap(err); cause != nil {
		message += ": " + cause.Error()
	}
	return message
}

// childWaitDelay is DefaultWaitDelay; a test shortens it.
var childWaitDelay = DefaultWaitDelay

func startChild(ctx context.Context, dir, executable string, args, env []string, streams cli.Streams) (func() error, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = dir
	cmd.Stdout = streams.Out
	cmd.Stderr = streams.Err
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.WaitDelay = childWaitDelay
	finish := configureProcess(cmd)
	var inputWriter *os.File
	// source is copied into the child's input pipe.
	var source io.Reader
	if input, ok := streams.In.(*os.File); ok && !isTerminal(input) {
		cmd.Stdin = input
	} else if streams.In != nil {
		// Passing a file keeps exec.Wait independent of the caller's Read.
		reader, writer, err := os.Pipe()
		if err != nil {
			return nil, safeerror.WrapFault(fault.Internal, "cannot create child input pipe", err)
		}
		defer reader.Close()
		cmd.Stdin = reader
		inputWriter = writer
		// A terminal is never read for the child: its pipe only stays open
		// until the child exits, so the child sees no end of input.
		if !ok {
			source = streams.In
		}
	}
	if err := cmd.Start(); err != nil {
		if inputWriter != nil {
			inputWriter.Close()
		}
		return nil, safeerror.WrapFault(fault.Missing, "cannot start "+filepath.Base(executable)+"; check that it is installed and the project directory exists", err)
	}
	if source != nil {
		go func() {
			defer inputWriter.Close()
			_, _ = io.Copy(inputWriter, source)
		}()
	}
	return func() error {
		err := cmd.Wait()
		finish()
		if inputWriter != nil {
			inputWriter.Close()
		}
		for _, output := range []io.Writer{streams.Out, streams.Err} {
			if prefixed, ok := output.(*prefixWriter); ok {
				prefixed.flush()
			}
		}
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
	return err
}

type prefixWriter struct {
	mu      *sync.Mutex
	out     io.Writer
	prefix  string
	pending []byte
	// failed, when set, receives the error of a write that fails.
	failed func(error)
}

func newPrefixWriter(mu *sync.Mutex, out io.Writer, prefix string) *prefixWriter {
	return &prefixWriter{mu: mu, out: out, prefix: prefix}
}

// Write serializes writes and emits prefixed lines, buffering incomplete lines shorter than 4096
// bytes.
func (w *prefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p...)
	for len(w.pending) > 0 {
		end := bytes.IndexByte(w.pending, '\n') + 1
		if end == 0 {
			if len(w.pending) < 4096 {
				break
			}
			end = len(w.pending)
		}
		line := append([]byte(w.prefix), w.pending[:end]...)
		if line[len(line)-1] != '\n' {
			line = append(line, '\n')
		}
		if _, err := w.out.Write(line); err != nil {
			if w.failed != nil {
				w.failed(err)
			}
			return 0, err
		}
		w.pending = w.pending[end:]
	}
	return len(p), nil
}

// flush emits a buffered incomplete line. It runs when a child that writes to w
// exits, so the line is not lost or continued by a later child. A build shares
// the server's writer, so its exit also ends a line the server has not finished.
func (w *prefixWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 {
		return
	}
	line := append([]byte(w.prefix), w.pending...)
	// The child is gone: nothing can be done about a failing output.
	_, _ = w.out.Write(append(line, '\n'))
	w.pending = nil
}
