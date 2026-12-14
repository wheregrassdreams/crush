//go:build unix

package fsext

import (
	"errors"
	"os"
	"syscall"
)

// syncDir flushes the directory entry created by a rename to stable storage.
// Some filesystems do not implement fsync on directories; that is treated as
// a no-op because the file data itself was already flushed before the rename.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOTSUP) {
		return syncErr
	}
	return closeErr
}
