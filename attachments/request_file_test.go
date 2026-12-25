package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// capturedFile is an upload as the HTTP multipart reader hands it to a handler: the
// request owns the file and permits one reader of it.
func capturedFile(t *testing.T, ctx context.Context, directory string, content io.Reader, name, media string) upload.File {
	t.Helper()
	const maximum = MaxBufferedBytes + 1<<20
	batch, err := upload.New(ctx, upload.Config{TempDirectory: directory, MaxBytes: maximum, MaxFileBytes: maximum, MaxFiles: 1, MaxReaders: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := batch.Close(); err != nil {
			t.Error(err)
		}
	})
	file, err := batch.Capture(ctx, content, name, media)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// A request upload is complete and hashed on disk already, so a large policy checks
// and stores that file. Any other source still needs its own temporary copy.
func TestLargePolicyReadsARequestFileWithoutASecondCopy(t *testing.T) {
	m := &Manager{config: Config{TempDirectory: t.TempDir()}}
	for name, test := range map[string]struct {
		prefix, hint, media string
		size                int64
	}{
		"buffered check": {`{"a":1}`, "application/json", "application/json", 7},
		"streamed check": {"\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00", "application/octet-stream", "video/quicktime", MaxBufferedBytes + 1},
	} {
		t.Run(name, func(t *testing.T) {
			content := func() io.Reader {
				return io.MultiReader(bytes.NewReader([]byte(test.prefix)), io.LimitReader(repeatedByte(' '), test.size-int64(len(test.prefix))))
			}
			file := capturedFile(t, t.Context(), t.TempDir(), content(), "movie.mov", test.hint)
			result, err := withFile(t.Context(), file, func(input Upload) (prepared, error) {
				result, err := prepare(t.Context(), m, largePolicy(), input)
				if err != nil {
					return result, err
				}
				assertSpoolEmpty(t, m.config.TempDirectory)
				body, err := result.body.open(t.Context())
				if err != nil {
					return result, err
				}
				digest := sha256.New()
				size, err := io.Copy(digest, body)
				if err != nil || size != test.size || storage.SHA256(digest.Sum(nil)) != result.digest {
					t.Error("prepared body differs from the request file", size, err)
				}
				return result, errors.Join(body.Close(), result.body.close())
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(result.info.MediaType) != test.media || result.info.Size != test.size || result.info.OriginalName != "movie.mov" {
				t.Fatal("request file lost its checked metadata", result.info)
			}
			spooled, err := prepare(t.Context(), m, largePolicy(), Upload{Source: content(), OriginalName: "movie.mov", ContentType: storage.MediaType(test.hint)})
			if err != nil || spooled.digest != result.digest || spooled.info != result.info {
				t.Fatal("request file and reader were prepared differently", spooled.info, result.info, err)
			}
			if entries, err := os.ReadDir(m.config.TempDirectory); err != nil || len(entries) != 1 {
				t.Fatal("ordinary reader has no temporary copy of its own", len(entries), err)
			}
			if err := spooled.body.close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLargePolicyRefusesARequestFileLikeAnyOther(t *testing.T) {
	m := &Manager{config: Config{TempDirectory: t.TempDir()}}
	videos := largePolicy()
	videos.AnyMedia, videos.Accepted = false, []storage.MediaType{"video/mp4"}
	bounded := largePolicy()
	bounded.MaxStoredBytes = MaxBufferedBytes
	file := capturedFile(t, t.Context(), t.TempDir(), io.LimitReader(repeatedByte('x'), MaxBufferedBytes+1), "movie.mp4", "video/mp4")
	for _, test := range []struct {
		policy Policy
		want   error
	}{{videos, invalid()}, {bounded, storage.LimitExceeded}} {
		_, err := withFile(t.Context(), file, func(input Upload) (prepared, error) { return prepare(t.Context(), m, test.policy, input) })
		if err == nil || !errors.Is(err, test.want) && err.Error() != test.want.Error() {
			t.Fatal("request file passed a policy that refuses it", err, test.want)
		}
	}
	assertSpoolEmpty(t, m.config.TempDirectory)
}

func TestPostgresPrepareFileStoresTheRequestFile(t *testing.T) {
	collection := Define(extensiontest.Members, "request-file", largePolicy())
	f := openAttachments(t, collection.Registration())
	// A second copy could not even be created here.
	f.manager.config.TempDirectory = filepath.Join(t.TempDir(), "missing")
	owner := member(t, 1)

	// A caller that detaches its operation from the request still finishes the upload
	// after the client left, as it did with a copy of its own.
	request, disconnect := context.WithCancel(t.Context())
	file := capturedFile(t, request, t.TempDir(), io.LimitReader(repeatedByte('x'), MaxBufferedBytes+1), "movie.mp4", "video/mp4")
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		disconnect()
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	prepared, err := withFile(context.WithoutCancel(request), file, func(input Upload) (Prepared[extensiontest.Member, int64], error) {
		return collection.Prepare(context.WithoutCancel(request), f.manager, owner, input)
	})
	if err != nil {
		t.Fatal("client disconnect ended a detached upload", err)
	}
	if row := journal(t, f, prepared.Operation()); row.State != string(Stored) || row.Size != MaxBufferedBytes+1 {
		t.Fatal("request file was not stored", row.State, row.Size)
	}
	f.backend.setPut(nil)

	// The disk checks what it stores against the digest of the request.
	directory := t.TempDir()
	changed := capturedFile(t, t.Context(), directory, io.LimitReader(repeatedByte('x'), MaxBufferedBytes+1), "movie.mp4", "video/mp4")
	parts, err := filepath.Glob(filepath.Join(directory, "*", "part-*"))
	if err != nil || len(parts) != 1 {
		t.Fatal("captured part is missing", parts, err)
	}
	part, err := os.OpenFile(parts[0], os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.WriteAt([]byte("y"), MaxBufferedBytes); err != nil || part.Close() != nil {
		t.Fatal(err)
	}
	if _, err := withFile(t.Context(), changed, func(input Upload) (Prepared[extensiontest.Member, int64], error) {
		return collection.Prepare(t.Context(), f.manager, owner, input)
	}); !errors.Is(err, storage.IntegrityFailed) {
		t.Fatal("changed temporary file was stored", err)
	}
}
