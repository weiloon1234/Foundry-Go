//go:build unix

package regularfile

import "syscall"

// The path may be replaced by a FIFO after the initial type check.
const nonblocking = syscall.O_NONBLOCK
