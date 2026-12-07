package file

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/weiloon1234/Foundry-Go/cache"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/cacheatomic"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const recordMagic = "FNDCACH1"
const recordMetadataBytes = 8 + 2 + 8 + 8 + 4 + 1
const recordHeaderBytes = recordMetadataBytes + sha256.Size

// maxRecordPayload is the largest payload any configuration can write. Records
// up to it parse normally; a payload above the current MaxValueBytes (written
// under an earlier, larger bound) is an over-bound miss, not corruption.
const maxRecordPayload = 64 << 20

// errCorrupt marks a record that fails envelope, address or checksum checks.
// Reads treat it as a miss; writes replace it and Forget removes it.
var errCorrupt = safeerror.NewFault(fault.Invalid, "corrupt file cache record")

// Records separate fixed metadata from raw payload. Integrity can be checked
// with a bounded copy buffer, without materializing values for Exists/Expire.
type fileRecord struct {
	file    *os.File
	address string
	expires time.Time
	size    int64
	digest  []byte
	hash    hash.Hash
}

// openRecord parses one record's header and address. Absent records return
// (nil, nil); corrupt ones return errCorrupt; other failures are I/O errors.
// key, when non-empty, must match the stored address.
func (b *Backend) openRecord(root *os.Root, name, key string) (*fileRecord, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, safe(err)
	}
	if !info.Mode().IsRegular() {
		return nil, errCorrupt
	}
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, safe(err)
	}
	fail := func(err error) (*fileRecord, error) {
		_ = f.Close()
		switch err {
		case errCorrupt, io.EOF, io.ErrUnexpectedEOF:
			return nil, errCorrupt
		default:
			return nil, safe(err)
		}
	}
	info, err = f.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Size() < recordHeaderBytes || info.Size() > maxRecordPayload+16384+recordHeaderBytes {
		return fail(errCorrupt)
	}
	header := make([]byte, recordHeaderBytes)
	if _, err = io.ReadFull(f, header); err != nil {
		return fail(err)
	}
	if string(header[:8]) != recordMagic || header[30] > 1 {
		return fail(errCorrupt)
	}
	keyBytes := int(binary.BigEndian.Uint16(header[8:10]))
	dataBytes := binary.BigEndian.Uint64(header[10:18])
	nanos := binary.BigEndian.Uint32(header[26:30])
	if keyBytes < 1 || keyBytes > 16384 || dataBytes > maxRecordPayload || info.Size() != int64(recordHeaderBytes+keyBytes)+int64(dataBytes) || nanos >= 1000000000 {
		return fail(errCorrupt)
	}
	address := make([]byte, keyBytes)
	if _, err = io.ReadFull(f, address); err != nil {
		return fail(err)
	}
	digest := sha256.Sum256(address)
	if hex.EncodeToString(digest[:])+".cache" != name || key != "" && key != string(address) {
		return fail(errCorrupt)
	}
	r := &fileRecord{file: f, address: string(address), size: int64(dataBytes), digest: header[recordMetadataBytes:], hash: sha256.New()}
	if header[30] == 1 {
		r.expires = time.Unix(int64(binary.BigEndian.Uint64(header[18:26])), int64(nanos)).UTC()
	} else if binary.BigEndian.Uint64(header[18:26]) != 0 || nanos != 0 {
		return fail(errCorrupt)
	}
	_, _ = r.hash.Write(header[:recordMetadataBytes])
	_, _ = r.hash.Write(address)
	return r, nil
}

// verify streams the payload through the checksum. A mismatch is errCorrupt.
func (r *fileRecord) verify(ctx context.Context, destination io.Writer) error {
	if _, err := copyRecord(ctx, io.MultiWriter(r.hash, destination), r.file, r.size); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return errCorrupt
		}
		return safe(err)
	}
	if !bytes.Equal(r.hash.Sum(nil), r.digest) {
		return errCorrupt
	}
	return nil
}

// openUsableRecord filters corrupt headers and over-bound records as misses.
// An I/O failure leaves the record's state unknown.
func (b *Backend) openUsableRecord(root *os.Root, name, key string) (*fileRecord, error) {
	r, err := b.openRecord(root, name, key)
	if errors.Is(err, errCorrupt) {
		return nil, nil
	}
	if err != nil || r == nil {
		return nil, err
	}
	if r.size > int64(b.config.MaxValueBytes) {
		_ = r.file.Close()
		return nil, nil
	}
	return r, nil
}

// load reads a record for a locked mutation or a lock-free read.
func (b *Backend) load(ctx context.Context, root *os.Root, name, key string, data bool) (*cacheatomic.Record, error) {
	r, err := b.openUsableRecord(root, name, key)
	if err != nil || r == nil {
		return nil, err
	}
	defer r.file.Close()
	var payload bytes.Buffer
	var destination io.Writer = io.Discard
	if data {
		payload.Grow(int(r.size))
		destination = &payload
	}
	if err = r.verify(ctx, destination); errors.Is(err, errCorrupt) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	current := &cacheatomic.Record{Expires: r.expires}
	if data {
		current.Data = payload.Bytes()
		if current.Data == nil {
			current.Data = []byte{}
		}
	}
	return current, nil
}

func (b *Backend) publish(ctx context.Context, root *os.Root, name, key string, shard int, expires time.Time, size int64, data io.Reader) error {
	if len(key) > 16384 || size < 0 || size > int64(b.config.MaxValueBytes) {
		return safeerror.NewFault(fault.Invalid, "invalid cache record size")
	}
	header := make([]byte, recordHeaderBytes)
	copy(header, recordMagic)
	binary.BigEndian.PutUint16(header[8:10], uint16(len(key)))
	binary.BigEndian.PutUint64(header[10:18], uint64(size))
	if !expires.IsZero() {
		binary.BigEndian.PutUint64(header[18:26], uint64(expires.Unix()))
		binary.BigEndian.PutUint32(header[26:30], uint32(expires.Nanosecond()))
		header[30] = 1
	}
	checksum := sha256.New()
	_, _ = checksum.Write(header[:recordMetadataBytes])
	_, _ = checksum.Write([]byte(key))
	// The shard in the name lets a sweep holding that shard's lock reclaim
	// orphans without racing an in-flight publication.
	temporary := pendingName(shard)
	f, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return safe(err)
	}
	defer root.Remove(temporary)
	_, err = f.Write(header)
	if err == nil {
		_, err = f.WriteString(key)
	}
	if err == nil {
		_, err = copyRecord(ctx, io.MultiWriter(f, checksum), data, size)
	}
	if err == nil {
		_, err = f.WriteAt(checksum.Sum(nil), recordMetadataBytes)
	}
	if err == nil && b.config.Sync {
		err = f.Sync()
	}
	err = safeerror.Join("operation failed", err, f.Close())
	if err != nil {
		return safe(err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = root.Rename(temporary, name); err != nil {
		return safe(err)
	}
	if b.config.Sync {
		return syncRoot(root)
	}
	return nil
}
func pendingName(shard int) string {
	return pendingPrefix + hex.EncodeToString([]byte{byte(shard)}) + "-" + rand.Text()
}
func copyRecord(ctx context.Context, dst io.Writer, src io.Reader, size int64) (int64, error) {
	buffer := make([]byte, 32<<10)
	limited := io.LimitReader(src, size)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := limited.Read(buffer)
		if n > 0 {
			written, writeErr := dst.Write(buffer[:n])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if err == io.EOF {
			if total != size {
				return total, io.ErrUnexpectedEOF
			}
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// Inspect validates the envelope, payload size and checksum without decoding or
// buffering payloads. Expire streams a new atomic record under the key's shard
// lock. Corrupt and over-bound records are absent and are never modified.
func (b *Backend) Inspect(ctx context.Context, key cache.EntryKey, inspect cacheatomic.Inspection) (bool, error) {
	root, leave, err := b.enter(ctx)
	if err != nil {
		return false, err
	}
	defer leave()
	name := filename(key)
	shard := shardOf(name)
	unlock, err := b.lockShard(ctx, root, shard)
	if err != nil {
		return false, err
	}
	defer unlock()
	r, err := b.openUsableRecord(root, name, key.String())
	if err != nil || r == nil {
		return false, err
	}
	defer r.file.Close()
	if err = r.verify(ctx, io.Discard); errors.Is(err, errCorrupt) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	expires, live, err := inspect(b.config.Clock.Now(), r.expires)
	if err != nil || !live || expires == nil {
		return live && err == nil, err
	}
	if _, err = r.file.Seek(int64(recordHeaderBytes+len(key.String())), io.SeekStart); err != nil {
		return false, safe(err)
	}
	if err = b.publish(ctx, root, name, key.String(), shard, *expires, r.size, r.file); err != nil {
		return false, err
	}
	return true, nil
}

func syncRoot(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return safe(err)
	}
	return safe(safeerror.Join("operation failed", dir.Sync(), dir.Close()))
}
