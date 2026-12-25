// Package regularfile opens ordinary files without waiting on special files.
package regularfile

import (
	"errors"
	"io/fs"
	"os"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ErrSpecial identifies a path whose file type is not regular.
var ErrSpecial = safeerror.New("expected a regular file")

// Reason says why a file could not be opened, without its path or the text of the
// system.
func Reason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "the file does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "the process may not read the file"
	case errors.Is(err, ErrSpecial):
		return "expected a regular file"
	default:
		return "the file cannot be read"
	}
}

// Open checks the path before opening it. Callers must also check the opened
// file's type before reading, since the path can change between operations.
func Open(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrSpecial
	}
	return os.OpenFile(path, os.O_RDONLY|nonblocking, 0)
}

// OpenIn is Open for a name inside root. It refuses a symbolic link.
func OpenIn(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrSpecial
	}
	return root.OpenFile(name, os.O_RDONLY|nonblocking, 0)
}
