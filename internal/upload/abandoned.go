package upload

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/filelock"
	"github.com/weiloon1234/Foundry-Go/internal/regularfile"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

const (
	partPrefix = "part-"
	// ownerName is the locked file inside a capture directory. The lock is taken under
	// ownerDraft and the file then renamed, so whoever sees an owner file sees a lock
	// that is held, or a process that is gone.
	ownerName  = "owner"
	ownerDraft = "owner-draft"
	// abandonedAfter protects a capture directory without an owner file. A process of
	// an earlier release, or one on a file system without locks, may still use it.
	abandonedAfter = 24 * time.Hour
)

// hold marks the new directory as used until the batch closes or its process ends.
// Without a lock the capture still works; only RemoveAbandoned then waits longer.
func (b *Batch) hold() {
	owner, err := b.root.OpenFile(ownerDraft, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	b.names[ownerDraft] = struct{}{}
	if locked, err := filelock.Try(owner); err != nil || !locked || b.root.Rename(ownerDraft, ownerName) != nil {
		_ = owner.Close()
		return
	}
	delete(b.names, ownerDraft)
	b.names[ownerName] = struct{}{}
	b.owner = owner
}

// RemoveAbandoned removes the capture directories that ended processes left inside
// directory; empty selects the operating system's temporary directory. Processes may
// share it: a living one holds the lock of each of its captures. A capture without an
// owner file is removed only after abandonedAfter without a change, and a directory
// with any content that a Batch does not create stays.
func RemoveAbandoned(directory string, now time.Time) error {
	return eachTemporary(directory, captureDirectoryPrefix, func(root *os.Root, entry fs.DirEntry) error {
		if !entry.IsDir() {
			return nil
		}
		capture, err := root.OpenRoot(entry.Name())
		if err != nil {
			return err
		}
		defer capture.Close()
		owner, err := regularfile.OpenIn(capture, ownerName)
		owned := err == nil
		if owned {
			defer owner.Close()
			if free, err := filelock.Try(owner); err != nil || !free {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// Nobody adds files any more: the lock is ours, or the age decides below.
		files, err := readDirectory(capture)
		if err != nil {
			return err
		}
		if !owned {
			info, err := capture.Stat(".")
			if err != nil {
				return err
			}
			changed := info.ModTime()
			for _, file := range files {
				if info, err = file.Info(); err != nil {
					return err
				}
				if info.ModTime().After(changed) {
					changed = info.ModTime()
				}
			}
			if now.Sub(changed) < abandonedAfter {
				return nil
			}
		}
		for _, file := range files {
			if name := file.Name(); !file.Type().IsRegular() || !strings.HasPrefix(name, partPrefix) && name != ownerName && name != ownerDraft {
				return safeerror.NewFault(fault.Conflict, "abandoned upload directory holds an unknown entry; remove it by hand")
			}
		}
		for _, file := range files {
			if err := removeName(capture, file.Name()); err != nil {
				return err
			}
		}
		return removeName(root, entry.Name())
	})
}

// RemoveAbandonedFiles removes the regular files with prefix inside directory whose
// exclusive lock is free. Their owner must lock the file and use only its descriptor,
// which stays valid when a file is removed before it could be locked.
func RemoveAbandonedFiles(directory, prefix string) error {
	return eachTemporary(directory, prefix, func(root *os.Root, entry fs.DirEntry) error {
		if !entry.Type().IsRegular() {
			return nil
		}
		file, err := regularfile.OpenIn(root, entry.Name())
		if err != nil {
			return err
		}
		defer file.Close()
		if free, err := filelock.Try(file); err != nil || !free {
			return err
		}
		return removeName(root, entry.Name())
	})
}

// eachTemporary visits the entries with prefix. An entry that another process is
// removing, or that belongs to another user of the directory, is not a failure.
func eachTemporary(directory, prefix string, visit func(*os.Root, fs.DirEntry) error) error {
	if directory == "" {
		directory = os.TempDir()
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return safeerror.WrapFailure(fault.Internal, "temporary directory is unavailable", err)
	}
	defer root.Close()
	entries, err := readDirectory(root)
	if err != nil {
		return safeerror.WrapFailure(fault.Internal, "temporary directory could not be read", err)
	}
	var failures []error
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if err := visit(root, entry); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission) {
			if _, owned := safeerror.OwnedMessage(err); !owned {
				err = safeerror.WrapFailure(fault.Internal, "abandoned temporary file could not be removed", err)
			}
			failures = append(failures, err)
		}
	}
	return safeerror.Join("operation failed", failures...)
}

func readDirectory(root *os.Root) ([]fs.DirEntry, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	return directory.ReadDir(-1)
}

func removeName(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
