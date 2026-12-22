//go:build !darwin && !linux

package console

import "os/exec"

// why: other platforms keep CommandContext's direct-child cancellation; process-group
// cancellation is verified on macOS and Linux only.
func configureProcess(*exec.Cmd) func(bool) { return func(bool) {} }
