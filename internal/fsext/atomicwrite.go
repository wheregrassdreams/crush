package fsext

import (
	"os"
	"path/filepath"
	"time"
)

// WriteFileAtomic writes data to path atomically and durably. The data is
// written to a temporary file in the same directory, flushed to stable
// storage, and renamed over path. On Unix the parent directory is flushed
// afterwards so the rename itself survives a crash. A failed write leaves the
// previous file intact.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomic(path, data, perm, (*os.File).Sync, syncDir)
}

// writeFileAtomic is WriteFileAtomic with the sync operations injectable so
// tests can observe them without tracing syscalls.
func writeFileAtomic(path string, data []byte, perm os.FileMode, syncFile func(*os.File) error, syncDir func(string) error) error {
	return writeFileAtomicWithRename(path, data, perm, syncFile, syncDir, renameFile)
}

// writeFileAtomicWithRename is writeFileAtomic with the rename step
// injectable so tests can force a rename failure and check cleanup.
func writeFileAtomicWithRename(path string, data []byte, perm os.FileMode, syncFile func(*os.File) error, syncDir func(string) error, rename func(tmp, path string) error) error {
	path = filepath.Clean(path)
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	discard := func() {
		f.Close()
		os.Remove(tmp)
	}

	if _, err := f.Write(data); err != nil {
		discard()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		discard()
		return err
	}
	if err := syncFile(f); err != nil {
		discard()
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

// renameFile renames tmp over path. On Windows the rename fails with
// ERROR_ACCESS_DENIED or ERROR_SHARING_VIOLATION while another process
// (antivirus, search indexer) or a concurrent reader briefly holds a handle
// on the destination, so transient failures are retried through the shared
// [RetryTransient] helper.
func renameFile(tmp, path string) error {
	return renameFileWith(tmp, path, os.Rename, isTransientFileError, time.Sleep)
}

// renameFileWith is renameFile with the rename call, transient classifier,
// and sleep injectable so the retry path is unit-testable on every platform.
func renameFileWith(tmp, path string, rename func(src, dst string) error, transient func(error) bool, sleep func(time.Duration)) error {
	return retryTransient(func() error { return rename(tmp, path) }, transient, transientRetryBudget, sleep)
}
