package local_test

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

// A local disk keeps its files across upgrades, and an older release may read them
// again after a rollback. A file is written as below, and such a file stays readable.
func TestStoredObjectKeepsItsFormat(t *testing.T) {
	const name, tag = "invoices/2026/7.txt", "000102030405060708090a0b0c0d0e0f"
	modified := time.Date(2026, 9, 14, 12, 0, 0, 123456000, time.UTC)
	header, err := hex.DecodeString("464e444f424a30310013000a000000000000000c00065b702c6dd240" + tag +
		"2f2d58cc146784b0f64283c8b2d4a822b06b54342e743b61aacad13b5f6a15a4")
	if err != nil {
		t.Fatal(err)
	}
	record := append(header, name+"text/plainstored bytes"...)

	config := local.DefaultConfig(t.TempDir())
	config.Clock = testkit.NewClock(modified)
	backend, err := local.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := storage.NewDisk("local", backend, storage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := disk.Close(t.Context()); err != nil {
			t.Error(err)
		}
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := disk.PutBytes(t.Context(), key(t, name), []byte("stored bytes"), storage.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.Root, "objects", "ac", "acf67e51046c5bb06fc76e9d13e7c8b0a21ff5e74231930e75fac460df4f2e80")
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The tag at 28 to 44 is random.
	if len(written) != len(record) || !bytes.Equal(written[:28], record[:28]) || !bytes.Equal(written[44:], record[44:]) {
		t.Errorf("a record is written in another format: %x", written)
	}

	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	data, info, err := disk.ReadBytes(t.Context(), key(t, name), 100, storage.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "stored bytes" || info.Object.ContentType != "text/plain" || info.Object.ETag != `"`+tag+`"` || !info.Object.Modified.UTC().Equal(modified) {
		t.Error("a record of an earlier release is read differently", string(data), info.Object)
	}
}
