//go:build darwin || linux

package http

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A multipart body without a pool shares its directory with other processes. The
// server removes what ended ones left before it accepts requests, and only that.
func TestServerRemovesAbandonedUploadsOfDirectoriesWithoutAPool(t *testing.T) {
	directory := t.TempDir()
	abandoned := filepath.Join(directory, "foundry-upload-killed")
	recent := filepath.Join(directory, "foundry-upload-recent")
	for _, path := range []string{abandoned, recent} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "part-left"), []byte("bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// The process of the first one ended: nobody holds the lock of its owner file.
	if err := os.WriteFile(filepath.Join(abandoned, "owner"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	router, err := NewRouter(multipartEndpoint(directory).Handle(func(context.Context, multipartRequestInput) (NoContent, error) {
		return NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	server := prepareUploadLifecycleServer(t, router)
	if _, err := os.Stat(abandoned); err != nil {
		t.Fatal("preparation changed the directory", err)
	}
	_, stop := runUploadLifecycleServer(t, server)
	defer stop()
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatal("start left the upload of an ended process", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatal("start removed an upload that may be in use", err)
	}
}
