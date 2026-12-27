package logging

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// maxFirstLineBytes bounds the part of a file that its reader ID depends on.
const maxFirstLineBytes = 4 << 10

// FileReader lists and reads the log file of another process and the archives
// that its rotation left. It takes no lock, changes nothing and cannot rotate,
// clear or delete, so the process that writes the file is not disturbed. It is
// safe for concurrent use; call Close when it is no longer needed.
type FileReader struct {
	root *os.Root
	name string
}

// OpenFileReader opens the directory of path, the SinkConfig.Path of the writing
// process. The path must be absolute and the directory must exist. The file need
// not: a process that has not started yet has no files to list.
// Example: reader, err := logging.OpenFileReader("/var/log/shop/default-worker.jsonl").
func OpenFileReader(path string) (*FileReader, error) {
	if err := validateFilePath(path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, safeerror.WrapFault(fault.Invalid, "cannot open log directory", err)
	}
	return &FileReader{root: root, name: filepath.Base(path)}, nil
}

// Files lists the active file first and then the archives, newest first. An ID
// stays the same in every process and after a restart. The ID of the active file
// changes when the file is rotated or cleared and when its first record arrives.
func (r *FileReader) Files(ctx context.Context) ([]FileInfo, error) {
	files := []FileInfo{}
	if err := r.each(ctx, func(_ *os.File, info FileInfo, _ FileID) (bool, error) {
		files = append(files, info)
		return true, nil
	}); err != nil {
		return nil, err
	}
	sortFiles(files)
	return files, nil
}

// ReadFile reads a bounded chunk of a listed file; offset -1 reads the tail. When
// the active file was rotated since it was listed, its old ID reads the archive
// that it became, and FileChunk.File names that archive. It returns fault.Conflict
// when the file was cleared or removed since it was listed, or when the offset is
// beyond its end: list the files again.
func (r *FileReader) ReadFile(ctx context.Context, request FileRead) (FileChunk, error) {
	if err := request.validate(); err != nil {
		return FileChunk{}, err
	}
	if err := request.ID.validate(); err != nil {
		return FileChunk{}, err
	}
	chunk, found := FileChunk{}, false
	err := r.each(ctx, func(file *os.File, info FileInfo, former FileID) (bool, error) {
		if info.ID != request.ID && former != request.ID {
			return true, nil
		}
		found = true
		var err error
		chunk, err = request.from(file, info)
		return false, err
	})
	if err == nil && !found {
		err = expiredFile()
	}
	return chunk, err
}

// Close releases the directory. Files and ReadFile then fail.
func (r *FileReader) Close() error {
	if r == nil || r.root == nil {
		return nil
	}
	return r.root.Close()
}

// visitFile gets each log file with the ID that it had as the active file.
type visitFile func(file *os.File, info FileInfo, former FileID) (more bool, err error)

// each visits the active file and its archives until visit returns false. The
// owner can rotate or remove a file at any time, so a missing one is skipped.
func (r *FileReader) each(ctx context.Context, visit visitFile) error {
	if ctx == nil || r == nil || r.root == nil {
		return safeerror.NewFault(fault.Invalid, "log file reading requires an open reader and a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if more, err := r.visit(r.name, visit); err != nil || !more {
		return err
	}
	// Listed after the active file was opened, so a rotation in between hides no file.
	archives, err := listArchives(r.root, r.name)
	if err != nil {
		return safeerror.WrapFault(fault.Internal, "cannot inspect log archives", err)
	}
	for _, archive := range archives {
		if err := ctx.Err(); err != nil {
			return err
		}
		if more, err := r.visit(archive.name, visit); err != nil || !more {
			return err
		}
	}
	return nil
}

func (r *FileReader) visit(name string, visit visitFile) (bool, error) {
	file, err := regularLogFile(r.root, name, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errLogFileChanged) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, safeerror.WrapFault(fault.Internal, "cannot inspect log file", err)
	}
	first, err := firstRecord(file)
	if err != nil {
		return false, safeerror.WrapFault(fault.Internal, "cannot read log file", err)
	}
	return visit(file, FileInfo{ID: contentID(name, first), Name: name, Active: name == r.name, Bytes: info.Size(), Modified: info.ModTime().UTC()}, contentID(r.name, first))
}

// firstRecord is empty until the first record is complete.
func firstRecord(file io.ReaderAt) ([]byte, error) {
	first := make([]byte, maxFirstLineBytes)
	n, err := file.ReadAt(first, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if end := bytes.IndexByte(first[:n], '\n'); end >= 0 {
		return first[:end], nil
	}
	if n < maxFirstLineBytes {
		return nil, nil
	}
	return first, nil
}

// contentID depends on the name and the first record. A new active file has the
// name of the old one and another first record, so a position in the old file is
// never read from the new one.
func contentID(name string, first []byte) FileID {
	digest := sha256.Sum256(append([]byte(name+"\n"), first...))
	return FileID(hex.EncodeToString(digest[:]))
}
