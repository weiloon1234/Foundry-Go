//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/storage"
)

// A FIFO with no writer must be rejected at once instead of blocking the open
// before the regular-file check.
func TestPutFileRejectsWriterlessFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	disk := diskFor(t, &backend{}, 1)
	object := testKey(t)
	result := make(chan error, 1)
	go func() {
		_, err := disk.PutFile(t.Context(), object, path, storage.PutOptions{})
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, storage.Invalid) {
			t.Fatal("FIFO accepted or misclassified", err)
		}
	case <-time.After(2 * time.Second):
		// Unblock the pending open so the goroutine can exit.
		if writer, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			defer writer.Close()
		}
		<-result
		t.Fatal("opening a FIFO blocked before validation")
	}
}
