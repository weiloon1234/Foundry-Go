//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/fault"
)

// NAME_FILE reads a regular file. A FIFO with no writer must be rejected at once
// instead of blocking the open before the regular-file check.
func TestFileVariantRejectsWriterlessFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	s := schema(t)
	lookup, _ := environment(map[string]string{"APP__DATABASE__PASSWORD_FILE": path})
	result := make(chan error, 1)
	go func() {
		_, _, err := s.Load(settings{}, config.Inputs[settings]{Prefix: "APP", Environment: lookup})
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, fault.Invalid) {
			t.Fatal("FIFO accepted or misclassified", err)
		}
	case <-time.After(2 * time.Second):
		// Unblock the pending open so the goroutine can exit.
		if writer, err := os.OpenFile(path, os.O_RDWR, 0); err == nil {
			defer writer.Close()
		}
		<-result
		t.Fatal("loading a FIFO-backed NAME_FILE blocked before validation")
	}
}
