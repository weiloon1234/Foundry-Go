// Package regularfile opens ordinary files without waiting on special files.
package regularfile

import (
	"os"

	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ErrSpecial identifies a path whose file type is not regular.
var ErrSpecial = safeerror.New("expected a regular file")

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
