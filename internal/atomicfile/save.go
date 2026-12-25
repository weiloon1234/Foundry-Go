// Package atomicfile publishes a complete local file under its final name.
package atomicfile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Save reads body to its end, closes it and gives the bytes the name path. A reader
// that verifies its content at EOF thereby decides whether the file appears. Until
// then the bytes are in a hidden file beside path, and an existing file at path stays
// as it was. Failures of body keep their own text.
func Save(path string, body io.ReadCloser) (err error) {
	open := true
	defer func() {
		if open {
			err = safeerror.Join("operation failed", err, body.Close())
		}
	}()
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() || path == "" {
		return safeerror.NewFault(fault.Invalid, "local path must name a new or an existing regular file")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return failed(err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".foundry-save-*")
	if err != nil {
		return failed(err)
	}
	saved := false
	defer func() {
		if !saved {
			_ = file.Close()
			if removeErr := os.Remove(file.Name()); removeErr != nil {
				err = safeerror.Join("operation failed", err, failed(removeErr))
			}
		}
	}()
	if _, err := io.Copy(file, body); err != nil {
		return failed(err)
	}
	open = false
	if err := body.Close(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return failed(err)
	}
	if err := file.Close(); err != nil {
		return failed(err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return failed(err)
	}
	saved = true
	return nil
}

func failed(err error) error {
	if _, owned := safeerror.OwnedMessage(err); owned {
		return err
	}
	return safeerror.WrapFailure(fault.Internal, "local file could not be written", err)
}
