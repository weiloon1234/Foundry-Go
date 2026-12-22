package http

import (
	"context"
	"io/fs"
	"os"
	"syscall"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// LocalDownload opens a regular file relative to an application-owned os.Root.
// The caller owns the root's lifecycle; Foundry owns each opened file. Paths use
// fs.ValidPath's relative slash-separated form and never come from display names.
// The root confines symlink resolution; a valid-looking path alone does not.
// The file reports application/octet-stream; set WithMediaType to a type the
// endpoint declared unless it declared that one.
func LocalDownload(root *os.Root, path string) Download {
	if root == nil || !fs.ValidPath(path) || path == "." {
		return Download{err: safeerror.NewFault(fault.Invalid, "local download requires a root and relative file path")}
	}
	return DownloadFrom(func(ctx context.Context) (DownloadContent, error) {
		if ctx == nil {
			return DownloadContent{}, safeerror.NewFault(fault.Invalid, "local download requires a context")
		}
		if err := ctx.Err(); err != nil {
			return DownloadContent{}, err
		}
		// Reject known non-files before opening. On Unix the open itself is
		// nonblocking, so a concurrent swap to a FIFO cannot stall before Stat.
		before, err := root.Stat(path)
		if err != nil {
			return DownloadContent{}, localDownloadError(err)
		}
		if !before.Mode().IsRegular() {
			return DownloadContent{}, safeerror.NewFault(fault.Invalid, "local download requires a regular file")
		}
		file, err := root.OpenFile(path, downloadOpenFlags, 0)
		if err != nil {
			return DownloadContent{}, localDownloadError(err)
		}
		// Returning the body even when Stat fails preserves ownership for the
		// response preparation boundary. Never abandon an opened resource here.
		content := DownloadContent{Body: file}
		info, err := file.Stat()
		if err != nil {
			return content, err
		}
		if !info.Mode().IsRegular() {
			return content, safeerror.NewFault(fault.Invalid, "local download requires a regular file")
		}
		content.Name, content.Modified = info.Name(), info.ModTime()
		content.MediaType = MediaType("application/octet-stream")
		if err := ctx.Err(); err != nil {
			return content, err
		}
		return content, nil
	})
}

func localDownloadError(err error) error {
	if missingFileError(err) {
		return NotFound.WithCause(err)
	}
	return err
}

// missingFileError reports a name that cannot name a file: nothing is there, the
// path continues below a regular file, or the filesystem refuses the name as too
// long. One bounded walk also covers errors from an application's filesystem.
func missingFileError(err error) bool {
	missing := false
	complete := errorgraph.Walk(err, func(current error) bool {
		missing = errorgraph.Matches(current, fs.ErrNotExist) ||
			errorgraph.Matches(current, syscall.ENOTDIR) ||
			errorgraph.Matches(current, syscall.ENAMETOOLONG)
		return !missing
	})
	return complete && missing
}
