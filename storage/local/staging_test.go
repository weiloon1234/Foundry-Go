//go:build darwin || linux

package local

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/value"
)

type stagingReaderFunc func([]byte) (int, error)

func (f stagingReaderFunc) Read(p []byte) (int, error) { return f(p) }

func stagingKey(t *testing.T, name string) storage.ObjectKey {
	t.Helper()
	key, err := storage.ParseKey(name)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestStagingAdmissionPreservesSmallWritesAndActualLifetime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		slots  int
		budget int64
		known  bool
	}{
		{"slots", 1, 16, true}, {"bytes-and-unknown-length", 2, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := DefaultConfig(t.TempDir())
			config.MaxObjectBytes = 8
			config.Staging = StagingLimits{MaxActive: tc.slots, MaxBytes: tc.budget, SmallObjectBytes: 2}
			backend, err := Open(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer backend.Close()
			size := storage.PutOptions{Size: value.Set[int64](4)}
			source := stagingKey(t, "copy-source")
			if _, err := backend.Put(t.Context(), source, strings.NewReader("copy"), size); err != nil {
				t.Fatal(err)
			}
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var once sync.Once
			defer func() { once.Do(func() { close(release) }); <-done }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			options := storage.PutOptions{}
			if tc.known {
				options = size
			}
			go func() {
				_, err := backend.Put(ctx, stagingKey(t, "held"), stagingReaderFunc(func([]byte) (int, error) {
					close(entered)
					<-release // Deliberately ignores cancellation: admission must remain held.
					return 0, io.ErrUnexpectedEOF
				}), options)
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("writer did not enter")
			}
			cancel()
			var reads atomic.Int64
			reject := stagingReaderFunc(func([]byte) (int, error) { reads.Add(1); return 0, io.EOF })
			if _, err := backend.Put(stagingBusyContext(t), stagingKey(t, "excess"), reject, size); !errors.Is(err, fault.Overloaded) {
				t.Fatal("large write admitted", err)
			}
			if reads.Load() != 0 {
				t.Fatal("overloaded write consumed its source")
			}
			if _, err := backend.Copy(stagingBusyContext(t), source, stagingKey(t, "copy-target"), storage.CopyOptions{}, 8); !errors.Is(err, fault.Overloaded) {
				t.Fatal("copy bypassed staging limits", err)
			}
			if _, err := backend.Put(t.Context(), stagingKey(t, "small"), strings.NewReader("ok"), storage.PutOptions{Size: value.Set[int64](2)}); err != nil {
				t.Fatal("small capacity lost", err)
			}
			once.Do(func() { close(release) })
			select {
			case err := <-done:
				done <- err // Leave the deferred drain responsible for joining the writer.
				if err == nil {
					t.Fatal("interrupted writer succeeded")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("writer did not exit")
			}
			if _, err := backend.Put(t.Context(), stagingKey(t, "recovered"), strings.NewReader("next"), size); err != nil {
				t.Fatal("capacity did not recover", err)
			}
			files, _ := filepath.Glob(filepath.Join(config.Root, stagingDirectory, tempPrefix+"*"))
			if len(files) != 0 {
				t.Fatal("staging survived cleanup", files)
			}
		})
	}
}

func TestStagingFailedCleanupRetainsBytesUntilItCanBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission fault requires an unprivileged filesystem owner")
	}
	config := DefaultConfig(t.TempDir())
	config.MaxObjectBytes = 8
	config.Staging = StagingLimits{MaxActive: 2, MaxBytes: 8, SmallObjectBytes: 2}
	backend, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	key := stagingKey(t, "failed-cleanup")
	path := filepath.Join(config.Root, stagingDirectory)
	defer os.Chmod(path, 0700)
	_, err = backend.Put(t.Context(), key, stagingReaderFunc(func([]byte) (int, error) {
		if err := os.Chmod(path, 0500); err != nil {
			return 0, err
		}
		return 0, io.ErrUnexpectedEOF
	}), storage.PutOptions{})
	var detail *storage.Error
	if err == nil || !errors.As(err, &detail) || !detail.Cleanup().IsSet() {
		t.Fatal("missing cleanup failure", err)
	}
	if _, err := backend.Put(t.Context(), stagingKey(t, "blocked"), strings.NewReader("next"), storage.PutOptions{}); !errors.Is(err, fault.Overloaded) || !errors.Is(err, fs.ErrPermission) {
		t.Fatal("an entry that cannot be removed released its bytes or hid the reason", err)
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Put(t.Context(), stagingKey(t, "recovered"), strings.NewReader("next"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if names := stagingEntries(t, config.Root); len(names) != 0 {
		t.Fatal("the failed cleanup was not repeated", names)
	}
}

// A store without staging limits has no admission that could remove the entry later.
func TestStagingStartRemovesInterruptedRecords(t *testing.T) {
	for _, limits := range []StagingLimits{{}, {MaxActive: 1, MaxBytes: 8, SmallObjectBytes: 2}} {
		config := DefaultConfig(t.TempDir())
		config.MaxObjectBytes = 8
		config.Staging = limits
		backend, err := Open(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		file, name, _, err := backend.createStaging(t.Context(), storage.PutOptions{}, storage.PutOperation)
		if err != nil {
			t.Fatal(err)
		}
		if reserved, ok := stagingReservation(name); !ok || (reserved == -1) != (limits == StagingLimits{}) {
			t.Fatal("staging limits did not decide the reservation", name)
		}
		if _, err := file.WriteString("orphaned"); err != nil {
			t.Fatal(err)
		}
		peer, err := Open(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		if names := stagingEntries(t, config.Root); !slices.Equal(names, []string{name}) {
			t.Fatal("start removed the entry of a living writer", names)
		}
		if err := errors.Join(file.Close(), peer.Close(), backend.Close()); err != nil {
			t.Fatal(err)
		}
		backend, err = Open(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		if names := stagingEntries(t, config.Root); len(names) != 0 {
			t.Fatal("start kept interrupted staging", names)
		}
		if _, err := backend.Put(t.Context(), stagingKey(t, "recovered"), strings.NewReader("next"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := backend.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStagingStartToleratesAnEntryThatCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission fault requires an unprivileged filesystem owner")
	}
	config := DefaultConfig(t.TempDir())
	config.MaxObjectBytes = 8
	config.Staging = StagingLimits{MaxActive: 1, MaxBytes: 8, SmallObjectBytes: 2}
	backend, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	file, name, _, err := backend.createStaging(t.Context(), storage.PutOptions{}, storage.PutOperation)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(file.Close(), backend.Close()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.Root, stagingDirectory)
	if err := os.Chmod(path, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0700)
	backend, err = Open(t.Context(), config)
	if err != nil {
		t.Fatal("a leftover kept the store from starting", err)
	}
	defer backend.Close()
	if names := stagingEntries(t, config.Root); !slices.Equal(names, []string{name}) {
		t.Fatal("unexpected staging", names)
	}
	if _, err := backend.Put(t.Context(), stagingKey(t, "blocked"), strings.NewReader("next"), storage.PutOptions{}); !errors.Is(err, fault.Overloaded) || !errors.Is(err, fs.ErrPermission) {
		t.Fatal("the blocked write did not report the reason", err)
	}
}

func TestStagingRecoveryIgnoresPublishedListingCeiling(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		name := "healthy"
		if orphan {
			name = "with-orphan"
		}
		t.Run(name, func(t *testing.T) {
			config := DefaultConfig(t.TempDir())
			config.MaxScan, config.MaxObjectBytes = 1, 8
			config.Staging = StagingLimits{MaxActive: 1, MaxBytes: 8, SmallObjectBytes: 2}
			backend, err := Open(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"one", "two", "three"} {
				if _, err := backend.Put(t.Context(), stagingKey(t, name), strings.NewReader("ok"), storage.PutOptions{Size: value.Set[int64](2)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := backend.Close(); err != nil {
				t.Fatal(err)
			}

			if orphan {
				directory := filepath.Join(config.Root, stagingDirectory)
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(directory, tempPrefix+strings.Repeat("b", 32)), []byte("orphaned"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			backend, err = Open(t.Context(), config)
			if err != nil {
				t.Fatal("published objects exceeded listing ceiling during recovery", err)
			}
			defer backend.Close()
			if names := stagingEntries(t, config.Root); len(names) != 0 {
				t.Fatal("recovery kept unreserved staging", names)
			}
			if _, err = backend.Put(t.Context(), stagingKey(t, "after-restart"), strings.NewReader("next"), storage.PutOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(config.Root, stagingDirectory, tempPrefix+strings.Repeat("c", 32)), []byte("orphaned"), 0600); err != nil {
				t.Fatal(err)
			}
			if removed, err := backend.Prune(t.Context(), time.Now().Add(-time.Hour), MaxPrune); err != nil || removed != 0 {
				t.Fatal("pruning ignored its age limit", removed, err)
			}
			if removed, err := backend.Prune(t.Context(), time.Now(), MaxPrune); err != nil || removed != 1 {
				t.Fatal("pruning scanned published shards or missed staging", removed, err)
			}
		})
	}
}

func TestStagingRecoveryReconcilesOtherOwners(t *testing.T) {
	for _, outcome := range []string{"publish", "abort", "prune", "admission"} {
		t.Run(outcome, func(t *testing.T) {
			config := DefaultConfig(t.TempDir())
			config.MaxObjectBytes = 8
			config.Staging = StagingLimits{MaxActive: 1, MaxBytes: 8, SmallObjectBytes: 2}
			writer, err := Open(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			var release func()
			if outcome == "publish" || outcome == "abort" {
				entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
				var once sync.Once
				release = func() { once.Do(func() { close(resume) }) }
				joined := false
				defer func() {
					release()
					if !joined {
						<-done
					}
				}()
				key := stagingKey(t, "live-writer")
				go func() {
					tail := stagingReaderFunc(func([]byte) (int, error) {
						close(entered)
						<-resume
						if outcome == "abort" {
							return 0, io.ErrUnexpectedEOF
						}
						return 0, io.EOF
					})
					_, err := writer.Put(context.Background(), key, io.MultiReader(strings.NewReader("payload"), tail), storage.PutOptions{})
					done <- err
				}()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("writer did not enter")
				}
				peer, err := Open(t.Context(), config)
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close()
				// Both backends must see the same root reservation. Restart cannot
				// create extra capacity, and Prune must respect the writer lock.
				if _, err := writer.Put(stagingBusyContext(t), stagingKey(t, "writer-full"), strings.NewReader("next"), storage.PutOptions{}); !errors.Is(err, fault.Overloaded) {
					t.Fatal("live reservation released early", err)
				}
				if _, err := peer.Put(stagingBusyContext(t), stagingKey(t, "peer-live"), strings.NewReader("next"), storage.PutOptions{}); !errors.Is(err, fault.Overloaded) {
					t.Fatal("foreign live writer was omitted from the root budget", err)
				}
				if n, err := peer.Prune(t.Context(), time.Now(), MaxPrune); err != nil || n != 0 {
					t.Fatal("live writer pruned", n, err)
				}
				release()
				err = <-done
				joined = true
				if (err != nil) != (outcome == "abort") {
					t.Fatal("unexpected writer outcome", err)
				}
				if _, err := peer.Put(t.Context(), stagingKey(t, "peer-after"), strings.NewReader("next"), storage.PutOptions{}); err != nil {
					t.Fatal("foreign writer left a stale charge", err)
				}
				return
			}
			peer, err := Open(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			// The entry appears after both started, as when a third process is killed.
			path := filepath.Join(config.Root, stagingDirectory, tempPrefix+strings.Repeat("a", 32))
			if err := os.WriteFile(path, []byte("orphaned"), 0600); err != nil {
				t.Fatal(err)
			}
			if outcome == "prune" {
				if n, err := peer.Prune(t.Context(), time.Now(), MaxPrune); err != nil || n != 1 {
					t.Fatal(n, err)
				}
			} else if _, err := peer.Put(t.Context(), stagingKey(t, "small"), strings.NewReader("ok"), storage.PutOptions{Size: value.Set[int64](2)}); err != nil {
				t.Fatal(err)
			} else if names := stagingEntries(t, config.Root); len(names) != 1 {
				t.Fatal("a write outside the budget scanned staging", names)
			}
			if _, err := writer.Put(t.Context(), stagingKey(t, "recovered"), strings.NewReader("next"), storage.PutOptions{Size: value.Set[int64](4)}); err != nil {
				t.Fatal("the entry of a dead writer retained its bytes", err)
			}
			if names := stagingEntries(t, config.Root); len(names) != 0 {
				t.Fatal("admission kept the entry of a dead writer", names)
			}
		})
	}
}

func stagingEntries(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, stagingDirectory))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if stagingName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func stagingBusyContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}
