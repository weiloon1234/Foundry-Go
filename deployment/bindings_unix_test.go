//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package deployment

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A descriptor must be a regular file. A FIFO with no writer must be rejected at
// once instead of blocking the open before the regular-file check.
func TestBindingsRejectWriterlessFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "descriptor")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := ReadBindings(path)
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("FIFO descriptor accepted")
		}
	case <-time.After(2 * time.Second):
		if writer, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			defer writer.Close()
		}
		<-result
		t.Fatal("reading a FIFO descriptor blocked before validation")
	}
}
