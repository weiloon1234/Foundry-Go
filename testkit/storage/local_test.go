package storage

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
)

func TestLocalHelperOwnsAnIsolatedProductionDisk(t *testing.T) {
	key, err := storage.ParseKey("test/record")
	if err != nil {
		t.Fatal(err)
	}
	var retained *storage.Disk
	t.Run("owner", func(t *testing.T) {
		retained = Local(t, "same-id")
		other := Local(t, "same-id")
		if _, err := retained.PutBytes(t.Context(), key, []byte("owned"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := other.Stat(t.Context(), key, storage.ReadOptions{}); err == nil {
			t.Fatal("temporary disks share data")
		}
		data, _, err := retained.ReadBytes(t.Context(), key, 20, storage.ReadOptions{})
		if err != nil || string(data) != "owned" {
			t.Fatal(err)
		}
	})
	if _, err := retained.Stat(t.Context(), key, storage.ReadOptions{}); err == nil {
		t.Fatal("owned disk remained open")
	}
}

type recordingTB struct {
	testing.TB
	failures []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

type gatedReader struct{ gate chan struct{} }

func (r gatedReader) Read([]byte) (int, error) { <-r.gate; return 0, io.EOF }

// storage.md: "A timed-out disk close does not release capacity early: wait for
// Disk.Done() before closing its backend." The helper's cleanup must not close
// the backend while an admitted write still holds the disk open.
func TestLocalHelperCleanupWaitsForAHeldWriteBeforeClosingTheBackend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key, err := storage.ParseKey("test/held")
		if err != nil {
			t.Fatal(err)
		}
		recorder := &recordingTB{TB: t}
		backend, err := local.Open(t.Context(), local.DefaultConfig(t.TempDir()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = backend.Close() })
		disk, err := storage.NewDisk("held", backend, storage.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		gate := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(gate) }) }
		defer release()
		put := make(chan struct{})
		go func() {
			defer close(put)
			_, _ = disk.Put(context.Background(), key, gatedReader{gate}, storage.PutOptions{})
		}()
		synctest.Wait()
		cleaned := make(chan struct{})
		backendClosed := make(chan struct{})
		go func() {
			defer close(cleaned)
			closeLocalDisk(recorder, disk, func() error {
				defer close(backendClosed)
				return backend.Close()
			})
		}()
		time.Sleep(4 * time.Second) // fake time: within the disk close budget
		synctest.Wait()
		select {
		case <-cleaned:
			t.Fatal("cleanup returned before the disk drained or its budget expired")
		default:
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		select {
		case <-cleaned:
			if len(recorder.failures) != 1 {
				t.Errorf("cleanup reported %d failures for a disk that did not drain", len(recorder.failures))
			}
		default:
			t.Error("cleanup did not return after the disk close budget expired")
		}
		select {
		case <-backendClosed:
			t.Error("backend closed while the disk still had a held write")
		default:
		}
		release()
		<-put
		<-cleaned
		<-backendClosed
	})
}
