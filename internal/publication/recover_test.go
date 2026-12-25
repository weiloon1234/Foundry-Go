package publication

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func snapshotFile(t *testing.T, dir, name string) File {
	t.Helper()
	file, err := ReadFile(filepath.Join(dir, name))
	if err != nil || !file.Exists {
		t.Fatalf("read snapshot %s: %v", name, err)
	}
	return file
}

func TestRecoveryRefusesChangedTargetsAndDamagedBackups(t *testing.T) {
	t.Parallel()
	if !automaticRecovery {
		t.Skip("advisory recovery adapter not implemented on this OS")
	}
	for _, scenario := range []string{"edited", "mode", "symlink", "backup"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			original := []byte(Header + "\npackage sample\n")
			write(t, dir, "user_foundry.gen.go", string(original))
			before := snapshotFile(t, dir, "user_foundry.gen.go")
			plan := Plan{Changes: map[string][]byte{"user_foundry.gen.go": append(append([]byte{}, original...), []byte("// next\n")...), manifestName: []byte("manifest")}, Before: map[string]File{"user_foundry.gen.go": before, manifestName: {}}}
			if err := prepareStaging(dir, plan); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(dir, LockName, "new-user_foundry.gen.go"), filepath.Join(dir, "user_foundry.gen.go")); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "edited":
				write(t, dir, "user_foundry.gen.go", "user's edit")
			case "mode":
				if err := os.Chmod(filepath.Join(dir, "user_foundry.gen.go"), before.Mode^0o200); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(filepath.Join(dir, "user_foundry.gen.go")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("models.go", filepath.Join(dir, "user_foundry.gen.go")); err != nil {
					t.Fatal(err)
				}
			case "backup":
				write(t, filepath.Join(dir, LockName), "old-user_foundry.gen.go", "damaged backup")
			}
			if _, err := Recover(t.Context(), dir); err == nil {
				t.Fatal("unsafe recovery accepted")
			}
			if _, err := os.Stat(filepath.Join(dir, LockName, journalName)); err != nil {
				t.Fatal("failed recovery lost journal")
			}
			if scenario == "edited" {
				data, err := os.ReadFile(filepath.Join(dir, "user_foundry.gen.go"))
				if err != nil || string(data) != "user's edit" {
					t.Fatal("user edit overwritten")
				}
			}
		})
	}
}

func TestRecoveryBeforeJournalAndUnsafeJournal(t *testing.T) {
	t.Parallel()
	if !automaticRecovery {
		t.Skip("advisory recovery adapter not implemented on this OS")
	}
	dir := t.TempDir()
	lock := filepath.Join(dir, LockName)
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	write(t, lock, stagingProtocol, "1\n")
	write(t, lock, "new-user_foundry.gen.go", "unpublished")
	if result, err := Recover(t.Context(), dir); err != nil || !result.Found || result.Kept || result.RolledBack {
		t.Fatalf("unpublished recovery: %+v %v", result, err)
	}
	if _, err := decodeJournal([]byte(`{"version":2,"guards":["."],"files":{"../escape.go":{"before":{},"after":{}}}}`)); err == nil || !strings.Contains(err.Error(), "unsafe journal target") {
		t.Fatal("unsafe journal path accepted")
	}
}

func TestRecoveryRestoresDeletedAndRemovesNewOutputs(t *testing.T) {
	t.Parallel()
	if !automaticRecovery {
		t.Skip("advisory recovery adapter not implemented on this OS")
	}
	dir := t.TempDir()
	original := []byte(Header + "\npackage sample\n")
	write(t, dir, "deleted_foundry.gen.go", string(original))
	deleted := snapshotFile(t, dir, "deleted_foundry.gen.go")
	plan := Plan{guards: []string{"."}, Changes: map[string][]byte{"created_foundry.gen.go": original, "deleted_foundry.gen.go": nil, manifestName: []byte("new manifest")}, Before: map[string]File{"created_foundry.gen.go": {}, "deleted_foundry.gen.go": deleted, manifestName: {}}}
	if err := prepareStaging(dir, plan); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, LockName, "new-created_foundry.gen.go"), filepath.Join(dir, "created_foundry.gen.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "deleted_foundry.gen.go")); err != nil {
		t.Fatal(err)
	}
	result, err := Recover(t.Context(), dir)
	if err != nil || !result.RolledBack {
		t.Fatalf("recovery: %+v, %v", result, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "deleted_foundry.gen.go")); err != nil || string(data) != string(original) {
		t.Fatal("deleted output not restored")
	}
	if State(snapshotFile(t, dir, "deleted_foundry.gen.go")) != State(deleted) {
		t.Fatal("deleted output permissions not restored")
	}
	if _, err := os.Stat(filepath.Join(dir, "created_foundry.gen.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("new output not removed")
	}
}

func TestRollbackPreservesConcurrentEdits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	original := []byte(Header + "\npackage sample\n")
	write(t, dir, "user_foundry.gen.go", string(original))
	plan := Plan{Changes: map[string][]byte{"user_foundry.gen.go": append(append([]byte{}, original...), []byte("// new\n")...), manifestName: []byte("manifest")}, Before: map[string]File{"user_foundry.gen.go": snapshotFile(t, dir, "user_foundry.gen.go"), manifestName: {}}}
	calls := 0
	err := Publish(t.Context(), dir, []Write{{Package{Dir: dir}, plan}}, nil, func(from, to string) error {
		calls++
		if calls == 2 {
			write(t, dir, "user_foundry.gen.go", "concurrent edit")
			return errors.New("publish failed")
		}
		return os.Rename(from, to)
	})
	if err == nil || !strings.Contains(err.Error(), "rollback refuses changed target") {
		t.Fatalf("error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "user_foundry.gen.go"))
	if err != nil || string(data) != "concurrent edit" {
		t.Fatal("rollback overwrote an edit")
	}
}

func TestPublicationRollsBackFailuresAndCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelMidway := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelMidway), func(t *testing.T) {
			dir := t.TempDir()
			original := []byte(Header + "\npackage sample\n")
			write(t, dir, "user_foundry.gen.go", string(original))
			before := snapshotFile(t, dir, "user_foundry.gen.go")
			plan := Plan{Changes: map[string][]byte{"user_foundry.gen.go": append(append([]byte{}, original...), []byte("// updated\n")...), manifestName: []byte("new manifest")}, Before: map[string]File{"user_foundry.gen.go": before, manifestName: {}}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			failure := errors.New("injected rename failure")
			rename := func(from, to string) error {
				calls++
				if calls == 2 && !cancelMidway {
					return failure
				}
				err := os.Rename(from, to)
				if calls == 1 && cancelMidway {
					cancel()
				}
				return err
			}
			err := Publish(ctx, dir, []Write{{Package{Dir: dir}, plan}}, nil, rename)
			if cancelMidway {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatal(err)
			}
			data, readErr := os.ReadFile(filepath.Join(dir, "user_foundry.gen.go"))
			if readErr != nil || string(data) != string(original) {
				t.Fatal("rollback did not restore original")
			}
			if State(snapshotFile(t, dir, "user_foundry.gen.go")) != State(before) {
				t.Fatal("rollback did not restore original file permissions")
			}
			if _, err := os.Stat(filepath.Join(dir, manifestName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed publication left manifest")
			}
			if _, err := os.Stat(filepath.Join(dir, LockName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("successful rollback retained staging")
			}
		})
	}
}

func TestGraphRecoveryRejectsSymlinkDirectoriesAndEscapingJournal(t *testing.T) {
	t.Parallel()
	if !automaticRecovery {
		t.Skip("advisory recovery adapter not implemented on this OS")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "state"), 0755); err != nil {
		t.Fatal(err)
	}
	var writes []Write
	for _, name := range []string{dir, filepath.Join(dir, "state")} {
		target := Package{Dir: name}
		plan, err := PlanGo(target, map[string][]byte{"a_foundry.gen.go": []byte(Header + "\npackage sample\n")})
		if err != nil {
			t.Fatal(err)
		}
		writes = append(writes, Write{target, plan})
	}
	plan, err := Combine(dir, writes)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareStaging(dir, plan); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Rename(filepath.Join(dir, "state"), filepath.Join(dir, "original-state")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "state")); err != nil {
		t.Fatal(err)
	}
	if _, err := Recover(t.Context(), dir); err == nil {
		t.Fatal("recovery followed a package symlink")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatal("recovery wrote outside its root")
	}
	for _, data := range []string{
		`{"version":2,"guards":[".","../outside"],"files":{"a_foundry.gen.go":{"before":{},"after":{}}}}`,
		`{"version":2,"guards":["."],"files":{"child/a_foundry.gen.go":{"before":{},"after":{}}}}`,
	} {
		if _, err := decodeJournal([]byte(data)); err == nil {
			t.Fatal("invalid graph journal scope accepted")
		}
	}
}
