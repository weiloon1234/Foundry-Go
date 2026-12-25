package attachments

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/storage"
)

func TestPostgresSaveFileWritesOnlyVerifiedBytes(t *testing.T) {
	f := openAttachments(t)
	owner := member(t, 1)
	file := attachmentOf(t, addText(t, f, testSingle, owner, "original"))
	folder := t.TempDir()
	path := filepath.Join(folder, "clip.txt")
	saved, err := testSingle.SaveFile(t.Context(), f.manager, owner, file.ID(), path)
	if err != nil || saved.ID() != file.ID() {
		t.Fatal("attachment was not saved", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "original" {
		t.Fatal("saved file differs", string(content), err)
	}
	// The journal knows the digest even when the disk returns other bytes of that length.
	executeSQL(t, f, `UPDATE foundry_attachments SET digest=repeat('0', 64) WHERE id=$1`, file.ID().String())
	if _, err := testSingle.SaveFile(t.Context(), f.manager, owner, file.ID(), path); !errors.Is(err, storage.IntegrityFailed) {
		t.Fatal("damaged attachment was saved", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "original" {
		t.Fatal("failed save changed the earlier file", string(content), err)
	}
	if _, err := testSingle.SaveFile(t.Context(), f.manager, member(t, 2), file.ID(), path); !errors.Is(err, database.NotFound) {
		t.Fatal("file of another owner was saved", err)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
		t.Fatal("failed save left a temporary file", len(entries), err)
	}
}
