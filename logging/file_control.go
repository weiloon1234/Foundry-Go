package logging

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// FileID identifies one log generation. It is not a filesystem path. Use it with
// the Sink or the FileReader that listed it: the two name a file differently.
type FileID string

// FileInfo never exposes an absolute server path. The IDs of a Sink expire when
// its process restarts, and the ID of the active file expires when it is cleared.
// After a rotation only ReadFile accepts the old ID and reads the archive.
type FileInfo struct {
	ID       FileID    `json:"id"`
	Name     string    `json:"name"`
	Active   bool      `json:"active"`
	Bytes    int64     `json:"bytes"`
	Modified time.Time `json:"modified"`
}

// FileRead bounds one byte-range read. Offset -1 requests the newest bytes.
// Consumers parse complete lines and use Next to continue; a range can end in
// the middle of a record. Data is owned by the caller and must be treated as text.
type FileRead struct {
	// ID selects the log file generation to read, as listed by Files. An ID that is not 64 bytes
	// long is invalid, and one that matches no file any more fails as a conflict.
	ID FileID
	// Offset is the byte position to start at. -1 starts at the newest Limit bytes; a position past the
	// end of the file fails as a conflict, and a value below -1 is invalid.
	Offset int64
	// Limit is the most bytes to read. It must be 1..MaxFileReadBytes.
	Limit int
}

// FileChunk contains a log file chunk and its continuation position.
type FileChunk struct {
	File         FileInfo
	Data         []byte
	Offset, Next int64
	More         bool
}

// MaxFileReadBytes is the largest FileRead.Limit; ReadFile refuses a larger one with fault.Invalid.
const MaxFileReadBytes = 1 << 20

// FileSink borrows an existing rotating file sink. Stacks, streams, borrowed
// loggers and file sinks without rotation are deliberately not file owners.
func (s *ChannelSet) FileSink(name ChannelName) (*Sink, error) {
	if s != nil && s.state != nil {
		for _, leaf := range s.state.leaves {
			if leaf.name == name && leaf.sink != nil && leaf.sink.state.config.Driver == File && !leaf.sink.state.config.Rotation.Disabled {
				return leaf.sink, nil
			}
		}
	}
	return nil, safeerror.NewFault(fault.Missing, "owned rotating log channel is unavailable")
}

// withFile stops admission under mu and waits for every accepted async record
// through a barrier outside the queue. Cancellation before the barrier does
// not perform the operation; once admitted the native file operation owns its
// result even if the caller's deadline ends.
func (s *Sink) withFile(ctx context.Context, work func(*rotatingFile) error) error {
	if ctx == nil || s == nil || s.state == nil {
		return safeerror.NewFault(fault.Invalid, "log file control requires an owner and context")
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if state.closed || state.target == nil {
		return safeerror.NewFault(fault.Closed, "log sink is not running")
	}
	file, ok := state.file.(*rotatingFile)
	if !ok {
		return safeerror.NewFault(fault.Missing, "sink has no owned rotating file")
	}
	if state.queue != nil {
		state.drainMu.Lock()
		if state.queuedBytes.Load() != 0 {
			done := make(chan struct{})
			state.drainDone = done
			state.drainMu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
			}
			state.drainMu.Lock()
			state.drainDone = nil
		}
		state.drainMu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return work(file)
}

func (f *rotatingFile) fileID(name string) FileID {
	generation := f.session
	if name == f.name {
		generation += ":" + strconv.FormatUint(f.generation, 10)
	}
	digest := sha256.Sum256([]byte(generation + ":" + name))
	return FileID(hex.EncodeToString(digest[:]))
}
func (f *rotatingFile) fileInfo(name string) (FileInfo, error) {
	info, err := f.root.Lstat(name)
	if err != nil {
		return FileInfo{}, err
	}
	if !info.Mode().IsRegular() {
		return FileInfo{}, safeerror.NewFault(fault.Invalid, "log file is not regular")
	}
	if name == f.name {
		if f.file == nil {
			return FileInfo{}, safeerror.NewFault(fault.Conflict, "active log is unavailable")
		}
		opened, err := f.file.Stat()
		if err != nil || !os.SameFile(opened, info) {
			return FileInfo{}, safeerror.NewFault(fault.Conflict, "active log identity changed")
		}
	}
	return FileInfo{ID: f.fileID(name), Name: name, Active: name == f.name, Bytes: info.Size(), Modified: info.ModTime().UTC()}, nil
}
func (f *rotatingFile) files() ([]FileInfo, error) {
	archives, err := listArchives(f.root, f.name)
	if err != nil {
		return nil, err
	}
	names := []string{f.name}
	for _, a := range archives {
		names = append(names, a.name)
	}
	result := make([]FileInfo, 0, len(names))
	for _, name := range names {
		info, err := f.fileInfo(name)
		if errors.Is(err, os.ErrNotExist) && name != f.name {
			continue
		} // retention won the race
		if err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	sortFiles(result)
	return result, nil
}

// sortFiles puts the active file first and then the newest archive.
func sortFiles(files []FileInfo) {
	slices.SortFunc(files, func(a, b FileInfo) int {
		if a.Active != b.Active {
			if a.Active {
				return -1
			}
			return 1
		}
		return strings.Compare(b.Name, a.Name)
	})
}
func (f *rotatingFile) findFile(id FileID) (FileInfo, error) {
	if err := id.validate(); err != nil {
		return FileInfo{}, err
	}
	files, err := f.files()
	if err != nil {
		return FileInfo{}, err
	}
	for _, info := range files {
		if info.ID == id {
			return info, nil
		}
	}
	return FileInfo{}, expiredFile()
}

// readable is findFile for a reader: an ID that the active file had before a
// rotation names the archive that the file became.
func (f *rotatingFile) readable(id FileID) (FileInfo, error) {
	for _, rotated := range f.rotated {
		if rotated.id == id {
			return f.fileInfo(rotated.archive)
		}
	}
	return f.findFile(id)
}

func (id FileID) validate() error {
	if len(id) != 64 {
		return safeerror.NewFault(fault.Invalid, "invalid log file identity")
	}
	return nil
}

func expiredFile() error {
	return safeerror.NewFault(fault.Conflict, "log file generation expired")
}

// Files lists files through the sink's file access operation.
func (s *Sink) Files(ctx context.Context) (files []FileInfo, err error) {
	err = s.withFile(ctx, func(f *rotatingFile) error { var err error; files, err = f.files(); return err })
	return
}

func (r FileRead) validate() error {
	if r.Offset < -1 || r.Limit < 1 || r.Limit > MaxFileReadBytes {
		return safeerror.NewFault(fault.Invalid, "invalid bounded log read")
	}
	return nil
}

// from reads the requested range of the listed file.
func (r FileRead) from(file io.ReaderAt, info FileInfo) (FileChunk, error) {
	offset := r.Offset
	if offset == -1 {
		offset = max(0, info.Bytes-int64(r.Limit))
	}
	if offset > info.Bytes {
		return FileChunk{}, safeerror.NewFault(fault.Conflict, "log read position expired")
	}
	data := make([]byte, min(int64(r.Limit), info.Bytes-offset))
	n, err := file.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return FileChunk{}, err
	}
	return FileChunk{File: info, Data: data[:n], Offset: offset, Next: offset + int64(n), More: offset+int64(n) < info.Bytes}, nil
}

// ReadFile reads a bounded file chunk; offset -1 reads the tail and an offset beyond the file
// returns a conflict fault. When the active file was rotated since it was listed, its old ID
// reads the archive that it became, and FileChunk.File names that archive.
func (s *Sink) ReadFile(ctx context.Context, request FileRead) (chunk FileChunk, err error) {
	if err := request.validate(); err != nil {
		return chunk, err
	}
	err = s.withFile(ctx, func(f *rotatingFile) error {
		var file *os.File
		info, err := f.readable(request.ID)
		if err == nil {
			file, err = regularLogFile(f.root, info.Name, os.O_RDONLY)
		}
		if errors.Is(err, os.ErrNotExist) {
			return expiredFile() // Retention removed the archive.
		}
		if err != nil {
			return err
		}
		defer file.Close()
		chunk, err = request.from(file, info)
		return err
	})
	return
}

// RotateFile preserves the old file as an archive and installs a fresh active
// descriptor. expected must identify the current active generation.
func (s *Sink) RotateFile(ctx context.Context, expected FileID) error {
	return s.withFile(ctx, func(f *rotatingFile) error {
		info, err := f.findFile(expected)
		if err != nil {
			return err
		}
		if !info.Active {
			return safeerror.NewFault(fault.Invalid, "rotation requires the active log")
		}
		if err := f.file.Sync(); err != nil {
			return err
		}
		return f.rotate(time.Now())
	})
}

// ClearFile truncates the owned descriptor; it never unlinks the active name.
// Accepted records before the barrier are cleared; later records append normally.
func (s *Sink) ClearFile(ctx context.Context, expected FileID) error {
	return s.withFile(ctx, func(f *rotatingFile) error {
		info, err := f.findFile(expected)
		if err != nil {
			return err
		}
		if !info.Active {
			return safeerror.NewFault(fault.Invalid, "clear requires the active log")
		}
		if err := f.file.Truncate(0); err != nil {
			return err
		}
		f.size, f.day = 0, calendarDay(time.Now(), f.zone)
		f.generation++
		return f.file.Sync()
	})
}

// DeleteArchive removes only a selected, closed archive of this owner.
func (s *Sink) DeleteArchive(ctx context.Context, id FileID) error {
	return s.withFile(ctx, func(f *rotatingFile) error {
		f.awaitCleanup()
		info, err := f.findFile(id)
		if err != nil {
			return err
		}
		if info.Active {
			return safeerror.NewFault(fault.Invalid, "cannot delete the active log")
		}
		if err := f.root.Remove(info.Name); err != nil {
			return err
		}
		return nil
	})
}
