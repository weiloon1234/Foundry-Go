package file_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/cache/file"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/cacheint"
	"github.com/weiloon1234/Foundry-Go/internal/cachetest"
	"github.com/weiloon1234/Foundry-Go/internal/filelock"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/testkit"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func key(t *testing.T, text string) cache.EntryKey {
	t.Helper()
	k, err := cache.NewEntryKey(keyspace.Namespace{Application: "file-contract", Environment: "test"}, "values", text)
	if err != nil {
		t.Fatal(err)
	}
	return k
}
func open(t *testing.T, c file.Config) *file.Backend {
	t.Helper()
	b, err := file.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return b
}
func TestSharedCacheContract(t *testing.T) {
	cachetest.Run(t, func(t *testing.T) (cachetest.Backend, func(string) cache.EntryKey) {
		b := open(t, file.DefaultConfig(t.TempDir()))
		return b, func(s string) cache.EntryKey { return key(t, s) }
	})
}

func TestSweepLeavesUnshardedPendingFilesInert(t *testing.T) {
	root := t.TempDir()
	config := file.DefaultConfig(root)
	config.PruneInterval = 0
	backend := open(t, config)
	for _, name := range []string{".pending-old-style", ".pending-00-orphan"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("unpublished"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := backend.Sweep(t.Context(), file.MaxPrune)
	if err != nil || result.Removed != 1 || result.Unrecognized != 1 {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".pending-old-style")); err != nil {
		t.Fatal("unrecognized temporary file was removed", err)
	}
	if err := backend.Put(t.Context(), key(t, "current"), []byte("published"), cache.Forever()); err != nil {
		t.Fatal(err)
	}
	data, found, err := backend.Get(t.Context(), key(t, "current"))
	if err != nil || !found || string(data) != "published" {
		t.Fatal("leftover temporary file affected readable data", found, err)
	}
}
func TestExpiryReopenCapacityAndOwnedRoot(t *testing.T) {
	source := testkit.NewClock(time.Now())
	c := file.DefaultConfig(t.TempDir())
	c.Clock = source
	c.MaxEntries = 1
	first := open(t, c)
	k := key(t, "value")
	if err := first.Put(t.Context(), k, []byte("old"), cache.For(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Add(t.Context(), key(t, "other"), []byte("new"), cache.Forever()); !errors.Is(err, fault.Invalid) {
		t.Fatal(err)
	}
	if got, _, _ := first.Get(t.Context(), k); string(got) != "old" {
		t.Fatal("capacity changed live entry")
	}
	if changed, err := first.Expire(t.Context(), k, cache.For(2*time.Second)); err != nil || !changed {
		t.Fatal(changed, err)
	}
	second := open(t, c)
	source.Advance(3 * time.Second)
	if hit, err := second.Exists(t.Context(), k); err != nil || hit {
		t.Fatal(hit, err)
	}
	if count, err := second.Prune(t.Context(), 1); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := second.Put(t.Context(), key(t, "other"), nil, cache.Forever()); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.Get(t.Context(), k); !errors.Is(err, fault.Closed) {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	path := filepath.Join(foreign, "owned-by-user")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Open(t.Context(), file.DefaultConfig(foreign)); err == nil {
		t.Fatal("unrelated root accepted")
	}
	entries, _ := os.ReadDir(foreign)
	if len(entries) != 1 {
		t.Fatal("unrelated root changed")
	}
}

// A crash during the first start can leave the beginning of the ownership marker.
func TestInterruptedFirstStartIsRepaired(t *testing.T) {
	marker := func(root string) string { return filepath.Join(root, ".foundry-cache") }
	owned := t.TempDir()
	open(t, file.DefaultConfig(owned))
	complete, err := os.ReadFile(marker(owned))
	if err != nil {
		t.Fatal(err)
	}
	for _, written := range [][]byte{nil, complete[:5]} {
		root := t.TempDir()
		if err := os.WriteFile(marker(root), written, 0600); err != nil {
			t.Fatal(err)
		}
		b := open(t, file.DefaultConfig(root))
		if err := b.Put(t.Context(), key(t, "value"), []byte("stored"), cache.Forever()); err != nil {
			t.Fatal(err)
		}
		if repaired, err := os.ReadFile(marker(root)); err != nil || !bytes.Equal(repaired, complete) {
			t.Fatal("marker was not completed", string(repaired), err)
		}
	}
	for name, content := range map[string][]byte{"other": []byte("other marker"), "beside": complete[:5]} {
		root := t.TempDir()
		if err := os.WriteFile(marker(root), content, 0600); err != nil {
			t.Fatal(err)
		}
		if name == "beside" {
			if err := os.WriteFile(filepath.Join(root, "owned-by-user"), []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := file.Open(t.Context(), file.DefaultConfig(root)); !errors.Is(err, fault.Invalid) {
			t.Fatal(name, "marker accepted", err)
		}
	}
}
func TestProcessAtomicCounters(t *testing.T) {
	if root := os.Getenv("FOUNDRY_FILE_CACHE_CHILD_ROOT"); root != "" {
		b := open(t, file.DefaultConfig(root))
		for range 16 {
			if _, err := b.Increment(t.Context(), key(t, "process"), 1, cache.Forever()); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	root := t.TempDir()
	b := open(t, file.DefaultConfig(root))
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestProcessAtomicCounters$")
			cmd.Env = append(os.Environ(), "FOUNDRY_FILE_CACHE_CHILD_ROOT="+root)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("child: %v %s", err, output)
			}
		})
	}
	wg.Wait()
	if got, err := b.Increment(t.Context(), key(t, "process"), 0, cache.Forever()); err != nil || got != 64 {
		t.Fatal(got, err)
	}
}
func TestSharedEntryContract(t *testing.T) {
	cachetest.RunBasicEntries(t, func(t *testing.T) (cachetest.BasicEntryBackend, func(string) cache.EntryKey) {
		b := open(t, file.DefaultConfig(t.TempDir()))
		return b, func(s string) cache.EntryKey { return key(t, s) }
	})
}

// records returns the paths of the record files under root.
func records(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".cache" {
			paths = append(paths, filepath.Join(root, entry.Name()))
		}
	}
	return paths
}
func TestCorruptRecordIsARemovableMiss(t *testing.T) {
	root := t.TempDir()
	source := testkit.NewClock(time.Now())
	c := file.DefaultConfig(root)
	c.Clock = source
	b := open(t, c)
	k := key(t, "corrupt")
	if err := b.Put(t.Context(), k, []byte("payload"), cache.Forever()); err != nil {
		t.Fatal(err)
	}
	paths := records(t, root)
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	path := paths[0]
	corrupt := func() []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data[len(data)-1] ^= 1
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return data
	}
	data := corrupt()
	if _, hit, err := b.Get(t.Context(), k); err != nil || hit {
		t.Fatal("corrupt record read", hit, err)
	}
	if found, err := b.Exists(t.Context(), k); err != nil || found {
		t.Fatal("corrupt existence accepted", found, err)
	}
	if changed, err := b.Expire(t.Context(), k, cache.For(time.Second)); err != nil || changed {
		t.Fatal("corrupt expiry accepted", changed, err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(data) {
		t.Fatal("expiry changed a corrupt record", err)
	}
	// A sweep skips and counts a corrupt header while reclaiming other expiry.
	if err := os.WriteFile(path, append([]byte("BROKEN!!"), data[8:]...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, hit, err := b.Get(t.Context(), k); err != nil || hit {
		t.Fatal("corrupt envelope read", hit, err)
	}
	if err := b.Put(t.Context(), key(t, "expired"), nil, cache.For(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "foreign"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	source.Advance(2 * time.Second)
	result, err := b.Sweep(t.Context(), file.MaxPrune)
	if err != nil || result.Removed != 1 || result.Corrupt != 1 || result.Unrecognized != 1 || result.Entries != 1 || !result.Complete {
		t.Fatalf("%+v %v", result, err)
	}
	if err := b.Put(t.Context(), k, []byte("replacement"), cache.Forever()); err != nil {
		t.Fatal("corrupt record was not replaceable", err)
	}
	if got, hit, err := b.Get(t.Context(), k); err != nil || !hit || string(got) != "replacement" {
		t.Fatal(string(got), hit, err)
	}
	corrupt()
	if value, err := b.Increment(t.Context(), k, 3, cache.Forever()); err != nil || value != 3 {
		t.Fatal("corrupt record blocked increment", value, err)
	}
	corrupt()
	if removed, err := b.Forget(t.Context(), k); err != nil || removed {
		t.Fatal("corrupt record reported as live", removed, err)
	}
	if paths := records(t, root); len(paths) != 0 {
		t.Fatal("corrupt record was not removed", paths)
	}
}
func TestPersistentContract(t *testing.T) {
	cachetest.RunPersistent(t, func(t *testing.T) cachetest.PersistentFixture {
		root := t.TempDir()
		source := testkit.NewClock(time.Now())
		return cachetest.PersistentFixture{
			Open: func(t *testing.T, maxEntries, maxValueBytes int) cachetest.PersistentBackend {
				c := file.DefaultConfig(root)
				c.Clock = source
				c.MaxEntries = maxEntries
				c.MaxValueBytes = maxValueBytes
				c.PruneInterval = 0
				return open(t, c)
			},
			Clock: source,
			Key: func(namespace keyspace.Namespace, logical string) cache.EntryKey {
				k, err := cache.NewEntryKey(namespace, "values", logical)
				if err != nil {
					t.Fatal(err)
				}
				return k
			},
		}
	})
}
func TestAutomaticPruningFollowsLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		source := testkit.NewClock(time.Now())
		c := file.DefaultConfig(root)
		c.Clock = source
		c.PruneInterval = time.Second
		b := open(t, c)
		if err := b.Put(t.Context(), key(t, "expiring"), []byte("value"), cache.For(time.Second)); err != nil {
			t.Fatal(err)
		}
		source.Advance(2 * time.Second)
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if len(records(t, root)) != 0 {
			t.Fatal("started backend did not prune")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := b.Close(ctx); err != nil {
			t.Fatal("close did not stop the pruner", err)
		}
		select {
		case <-b.Done():
		default:
			t.Fatal("closed backend is not done")
		}
	})
}
func TestPruneIntervalValidation(t *testing.T) {
	c := file.DefaultConfig(t.TempDir())
	if c.PruneInterval != time.Minute {
		t.Fatal(c.PruneInterval)
	}
	for interval, valid := range map[time.Duration]bool{0: true, time.Second: true, 24 * time.Hour: true, -time.Second: false, time.Millisecond: false, 25 * time.Hour: false} {
		c.PruneInterval = interval
		if err := c.Validate(); (err == nil) != valid {
			t.Fatal(interval, err)
		}
	}
}
func TestCloseCancelsContendedStartup(t *testing.T) {
	path := t.TempDir()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	release, err := filelock.Acquire(t.Context(), root, ".foundry-cache.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	b, err := file.Prepare(file.DefaultConfig(path))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() { started <- b.Start(context.Background()) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	// Close may win before Start enters, or cancel it while it waits for the lock.
	if err = b.Close(ctx); err != nil {
		t.Fatal("close blocked on startup lock", err)
	}
	select {
	case err := <-started:
		if err == nil {
			t.Fatal("contended startup unexpectedly succeeded")
		}
	case <-ctx.Done():
		t.Fatal("startup did not stop")
	}
}

func TestZeroBackendHasNoLifecycle(t *testing.T) {
	var b file.Backend
	if err := b.Start(t.Context()); err == nil {
		t.Fatal("zero backend started")
	}
	if err := b.Close(t.Context()); err == nil {
		t.Fatal("zero backend accepted lifecycle")
	}
}

func TestAddNeverOverwritesALiveRecordItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not restrict root")
	}
	root := t.TempDir()
	b := open(t, file.DefaultConfig(root))
	k := key(t, "unreadable")
	if err := b.Put(t.Context(), k, []byte("original"), cache.Forever()); err != nil {
		t.Fatal(err)
	}
	paths := records(t, root)
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	if err := os.Chmod(paths[0], 0); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if !restored {
			restored = true
			if err := os.Chmod(paths[0], 0600); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(restore)
	if _, _, err := b.Get(t.Context(), k); err == nil {
		t.Error("Get reported an unreadable record as absence instead of failure")
	}
	added, err := b.Add(t.Context(), k, []byte("replacement"), cache.Forever())
	if err == nil {
		t.Error("Add succeeded over a record it could not read", added)
	}
	restore()
	got, err := os.ReadFile(paths[0])
	if err != nil || !bytes.Contains(got, []byte("original")) || bytes.Contains(got, []byte("replacement")) {
		t.Fatalf("live record was replaced: %q %v", got, err)
	}
	if err := os.Chmod(paths[0], 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Put(t.Context(), k, []byte("replacement"), cache.Forever()); err != nil {
		t.Fatal("explicit replacement read the old record", err)
	}
	if got, hit, err := b.Get(t.Context(), k); err != nil || !hit || string(got) != "replacement" {
		t.Fatal("explicit replacement did not publish", string(got), hit, err)
	}
}

// docs/guides/caching.md "Counters": existing counters keep their expiry, and a
// live counter that cannot be read must not be replaced by a fresh one.
func TestIncrementNeverOverwritesALiveCounterItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not restrict root")
	}
	root := t.TempDir()
	source := testkit.NewClock(time.Now())
	config := file.DefaultConfig(root)
	config.Clock, config.PruneInterval = source, 0
	b := open(t, config)
	k := key(t, "counter")
	if _, err := b.Increment(t.Context(), k, 41, cache.For(time.Minute)); err != nil {
		t.Fatal(err)
	}
	paths := records(t, root)
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	if err := os.Chmod(paths[0], 0); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if !restored {
			restored = true
			if err := os.Chmod(paths[0], 0600); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(restore)
	if changed, err := b.Expire(t.Context(), k, cache.Forever()); changed || !errors.Is(err, os.ErrPermission) {
		t.Error("Expire did not report the unreadable counter's read failure", changed, err)
	}
	if found, err := b.Exists(t.Context(), k); found || !errors.Is(err, os.ErrPermission) {
		t.Error("Exists did not report the unreadable counter's read failure", found, err)
	}
	if removed, err := b.Forget(t.Context(), k); removed || !errors.Is(err, os.ErrPermission) {
		t.Error("Forget did not report the unreadable counter's read failure", removed, err)
	}
	value, err := b.Increment(t.Context(), k, 1, cache.Forever())
	if err == nil {
		t.Error("Increment succeeded over a counter it could not read", value)
	}
	restore()
	if got, hit, err := b.Get(t.Context(), k); err != nil || !hit || cacheintValue(t, got) != 41 {
		t.Fatalf("live counter was replaced: %v %v %v", got, hit, err)
	}
	source.Advance(2 * time.Minute)
	if _, hit, err := b.Get(t.Context(), k); err != nil || hit {
		t.Fatal("the counter's finite expiry was replaced by Forever", hit, err)
	}
}

func cacheintValue(t *testing.T, data []byte) int64 {
	t.Helper()
	v, err := cacheint.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestStartupAndSweepContinuePastAnUnreadableRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not restrict root")
	}
	root := t.TempDir()
	source := testkit.NewClock(time.Now())
	config := file.DefaultConfig(root)
	config.Clock, config.PruneInterval = source, 0
	b := open(t, config)
	if err := b.Put(t.Context(), key(t, "unreadable"), []byte("payload"), cache.For(time.Second)); err != nil {
		t.Fatal(err)
	}
	path := records(t, root)[0]
	if err := b.Put(t.Context(), key(t, "expired"), nil, cache.For(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	source.Advance(2 * time.Second)
	b = open(t, config)
	result, err := b.Sweep(t.Context(), file.MaxPrune)
	if err != nil || result.Corrupt != 1 || result.Removed != 1 || !slices.Equal(records(t, root), []string{path}) {
		t.Fatal("sweep did not leave the unreadable file and reclaim the healthy expired file", result, err)
	}
}

func TestSweepSkipsAndCountsChecksumCorruptRecords(t *testing.T) {
	root := t.TempDir()
	source := testkit.NewClock(time.Now())
	c := file.DefaultConfig(root)
	c.Clock = source
	b := open(t, c)
	if err := b.Put(t.Context(), key(t, "checksum"), []byte("payload"), cache.For(time.Second)); err != nil {
		t.Fatal(err)
	}
	paths := records(t, root)
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err = os.WriteFile(paths[0], data, 0600); err != nil {
		t.Fatal(err)
	}
	source.Advance(2 * time.Second)
	result, err := b.Sweep(t.Context(), file.MaxPrune)
	if err != nil || result.Corrupt != 1 || result.Removed != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if len(records(t, root)) != 1 {
		t.Fatal("checksum-corrupt record was deleted as ordinary expiry")
	}
}

func TestSweepCountsChecksumCorruptionAfterRemovalLimit(t *testing.T) {
	root := t.TempDir()
	source := testkit.NewClock(time.Now())
	config := file.DefaultConfig(root)
	config.Clock, config.PruneInterval = source, 0
	b := open(t, config)
	// First digest bytes 0 and 1 are processed in that shard order.
	var paths [2]string
	for i := range 10000 {
		k := key(t, fmt.Sprintf("sweep-%d", i))
		digest := sha256.Sum256([]byte(k.String()))
		shard := digest[0]
		if shard > 1 || paths[shard] != "" {
			continue
		}
		if err := b.Put(t.Context(), k, []byte("payload"), cache.For(time.Second)); err != nil {
			t.Fatal(err)
		}
		paths[shard] = filepath.Join(root, fmt.Sprintf("%x.cache", digest))
		if paths[0] != "" && paths[1] != "" {
			break
		}
	}
	if paths[0] == "" || paths[1] == "" {
		t.Fatal("could not put records in both fixture shards")
	}
	data, err := os.ReadFile(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err = os.WriteFile(paths[1], data, 0600); err != nil {
		t.Fatal(err)
	}
	source.Advance(2 * time.Second)
	result, err := b.Sweep(t.Context(), 1)
	if err != nil || !result.Complete || result.Removed != 1 || result.Corrupt != 1 || !slices.Equal(records(t, root), paths[1:]) {
		t.Fatal("the removal limit hid corruption in a later shard", result, err)
	}
}

// A lowered MaxEntries leaves more files than one prune pass inspects; a flush
// must still remove every record of the namespace.
func TestFlushNamespaceReachesEveryRecordOfAnOverFullRoot(t *testing.T) {
	const written = 300
	config := file.DefaultConfig(t.TempDir())
	config.PruneInterval, config.Sync, config.MaxEntries = 0, false, 1000
	first := open(t, config)
	for i := range written {
		if err := first.Put(t.Context(), key(t, fmt.Sprintf("flush-%d", i)), []byte("payload"), cache.Forever()); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	config.MaxEntries = 1
	second := open(t, config)
	removed, err := second.FlushNamespace(t.Context(), keyspace.Namespace{Application: "file-contract", Environment: "test"})
	if err != nil || removed != written {
		t.Fatal("flush was partial", removed, err)
	}
	if left := records(t, config.Root); len(left) != 0 {
		t.Fatal("records survived the flush", len(left))
	}
}

// Processes sharing a root may start it for the first time together. The
// interleaving cannot be forced, so many rounds make it likely.
func TestConcurrentFirstStartsOfAnEmptyRootSucceed(t *testing.T) {
	for range 200 {
		config := file.DefaultConfig(t.TempDir())
		config.PruneInterval = 0
		failures := make(chan error, 8)
		var wg sync.WaitGroup
		for range cap(failures) {
			wg.Go(func() {
				backend, err := file.Open(t.Context(), config)
				if err == nil {
					err = backend.Close(context.Background())
				}
				if err != nil {
					failures <- err
				}
			})
		}
		wg.Wait()
		select {
		case err := <-failures:
			t.Fatal("concurrent first start failed", err)
		default:
		}
	}
}
