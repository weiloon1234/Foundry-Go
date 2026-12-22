package console

import (
	"context"
	"encoding/json"
	"io"
	"os"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type setupResult struct {
	Created  []string `json:"created"`
	Existing []string `json:"existing"`
}

func (s *session[S]) setup(ctx context.Context, _ noArgs, streams cli.Streams) error {
	root, err := os.OpenRoot(s.console.root)
	if err != nil {
		return safeerror.WrapFault(fault.Internal, "cannot open setup directory", err)
	}
	defer root.Close()
	result := setupResult{Created: []string{}, Existing: []string{}}
	finish := func(err error) error {
		// why: completed mutations are reported even after a later failure; they are never retried
		// because reporting failed, and an existing file is never rolled back.
		return safeerror.Join("setup report could not be written", err, json.NewEncoder(streams.Out).Encode(result))
	}
	for _, path := range s.console.app.Setup.Directories {
		if err := ctx.Err(); err != nil {
			return finish(err)
		}
		info, err := root.Lstat(path)
		if err == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return finish(safeerror.NewFault(fault.Invalid, "setup runtime directory conflicts with an existing file or symlink"))
			}
			result.Existing = append(result.Existing, path)
			continue
		}
		if !os.IsNotExist(err) {
			return finish(safeerror.WrapFault(fault.Internal, "cannot inspect setup directory", err))
		}
		if err := root.Mkdir(path, 0700); err != nil {
			return finish(safeerror.WrapFault(fault.Internal, "cannot create setup directory", err))
		}
		result.Created = append(result.Created, path)
	}
	for _, file := range s.console.app.Setup.Files {
		created, err := copyExample(ctx, root, file.Example, file.Local)
		if created {
			result.Created = append(result.Created, file.Local)
		} else if err == nil {
			result.Existing = append(result.Existing, file.Local)
		}
		if err != nil {
			return finish(err)
		}
	}
	return finish(nil)
}

func copyExample(ctx context.Context, root *os.Root, example, local string) (bool, error) {
	info, err := root.Lstat(local)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, safeerror.NewFault(fault.Invalid, "existing "+local+" must be a regular file")
		}
		return false, nil
	}
	if !os.IsNotExist(err) {
		return false, safeerror.WrapFault(fault.Internal, "cannot inspect "+local, err)
	}
	info, err = root.Lstat(example)
	if err != nil || !info.Mode().IsRegular() {
		return false, safeerror.NewFault(fault.Missing, "setup requires a regular "+example+" in the project")
	}
	source, err := root.Open(example)
	if err != nil {
		return false, safeerror.WrapFault(fault.Internal, "cannot read "+example, err)
	}
	defer source.Close()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	destination, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, safeerror.WrapFault(fault.Internal, "cannot create "+local+"; existing files are preserved", err)
	}
	_, copyErr := io.Copy(destination, source)
	if err := safeerror.Join("cannot write setup file", copyErr, destination.Close()); err != nil {
		return true, safeerror.WrapFault(fault.Internal, local+" was created but could not be completely written; inspect it before use", err)
	}
	return true, nil
}
