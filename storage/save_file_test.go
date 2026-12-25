package storage_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestSaveFilePublishesOnlyCompleteVerifiedFiles(t *testing.T) {
	const content = "complete object"
	key := testKey(t)
	failure := errors.New("connection reset")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   error
	}{
		{"damaged bytes of the same length", strings.NewReader("complete objecT"), storage.IntegrityFailed},
		{"short body", strings.NewReader("complete"), storage.Unavailable},
		{"longer body", strings.NewReader(content + "!"), storage.IntegrityFailed},
		{"broken connection", io.MultiReader(strings.NewReader("complete"), &brokenReader{err: failure}), failure},
		{"canceled", io.MultiReader(strings.NewReader("complete"), &brokenReader{before: cancel, err: context.Canceled}), context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			folder := t.TempDir()
			path := filepath.Join(folder, "video.mp4")
			reader := io.Reader(strings.NewReader(content))
			var closes int
			disk := diskFor(t, &backend{open: func(context.Context, storage.ObjectKey, storage.ReadOptions) (io.ReadCloser, storage.ReadInfo, error) {
				object := metadata(key, int64(len(content)))
				object.Checksum = value.Set(storage.SHA256(sha256.Sum256([]byte(content))))
				return closeCounter{reader, &closes}, storage.ReadInfo{Object: object, Length: object.Size}, nil
			}}, 1)
			info, err := disk.SaveFile(ctx, key, path, storage.ReadOptions{})
			if err != nil || info.Length != int64(len(content)) || closes != 1 {
				t.Fatal("complete object was not saved", err, closes)
			}
			reader = test.reader
			if _, err := disk.SaveFile(ctx, key, path, storage.ReadOptions{}); !errors.Is(err, test.want) || closes != 2 {
				t.Fatal("incomplete object was accepted or misclassified", err, closes)
			}
			saved, err := os.ReadFile(path)
			if err != nil || string(saved) != content {
				t.Fatal("failed save changed the earlier file", string(saved), err)
			}
			if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
				t.Fatal("failed save left a temporary file", len(entries), err)
			}
		})
	}
}

// A caller that knows the length copies exactly that many bytes and never asks for EOF.
func TestCompleteReadHoldsBackTheLastBytesOfADamagedObject(t *testing.T) {
	const content, damaged = "complete object", "complete objecT"
	key := testKey(t)
	for _, test := range []struct {
		name   string
		stored string
		chunks func(io.Reader) io.Reader
		want   error
	}{
		{"complete", content, nil, nil},
		{"damaged", damaged, nil, storage.IntegrityFailed},
		{"damaged, one byte a read", damaged, iotest.OneByteReader, storage.IntegrityFailed},
		{"damaged, EOF with the last bytes", damaged, iotest.DataErrReader, storage.IntegrityFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			disk := diskFor(t, &backend{open: func(context.Context, storage.ObjectKey, storage.ReadOptions) (io.ReadCloser, storage.ReadInfo, error) {
				object := metadata(key, int64(len(content)))
				object.Checksum = value.Set(storage.SHA256(sha256.Sum256([]byte(content))))
				reader := io.Reader(strings.NewReader(test.stored))
				if test.chunks != nil {
					reader = test.chunks(reader)
				}
				return io.NopCloser(reader), storage.ReadInfo{Object: object, Length: object.Size}, nil
			}}, 1)
			reader, _, err := disk.Open(t.Context(), key, storage.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			copied, err := io.CopyN(io.Discard, reader, int64(len(content)))
			if !errors.Is(err, test.want) || (copied == int64(len(content))) != (test.want == nil) {
				t.Fatalf("copied %d of %d bytes: %v", copied, len(content), err)
			}
			if n, err := reader.Read(make([]byte, 8)); test.want != nil && (n != 0 || !errors.Is(err, test.want)) || test.want == nil && err != io.EOF {
				t.Fatalf("the next read returned %d bytes and %v", n, err)
			}
		})
	}
}

func TestSaveFileRefusesPathsThatItCannotReplace(t *testing.T) {
	key := testKey(t)
	disk := diskFor(t, &backend{open: func(context.Context, storage.ObjectKey, storage.ReadOptions) (io.ReadCloser, storage.ReadInfo, error) {
		return io.NopCloser(strings.NewReader("new")), storage.ReadInfo{Object: metadata(key, 3), Length: 3}, nil
	}}, 1)
	folder := t.TempDir()
	link := filepath.Join(folder, "link")
	if err := os.Symlink(filepath.Join(folder, "target"), link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]error{"": fault.Invalid, folder: fault.Invalid, link: fault.Invalid, filepath.Join(folder, "missing", "file"): fs.ErrNotExist} {
		if _, err := disk.SaveFile(t.Context(), key, path, storage.ReadOptions{}); !errors.Is(err, want) {
			t.Fatal("unusable path was accepted or misclassified", path, err)
		}
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
		t.Fatal("refused save left a file", len(entries), err)
	}
	if active := disk.Stats().Streams; active != 0 {
		t.Fatal("refused save kept its stream slot", active)
	}
}

type closeCounter struct {
	io.Reader
	closes *int
}

func (c closeCounter) Close() error { *c.closes++; return nil }

type brokenReader struct {
	before func()
	err    error
}

func (r *brokenReader) Read([]byte) (int, error) {
	if r.before != nil {
		r.before()
	}
	return 0, r.err
}
