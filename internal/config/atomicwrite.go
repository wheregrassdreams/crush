package config

import (
	"os"

	"github.com/charmbracelet/crush/internal/fsext"
)

// atomicWriteFile writes data to a file atomically and durably by writing to
// a unique temporary file in the same directory, syncing it, and renaming it
// into place. This prevents concurrent readers from observing a
// partially-written file and keeps the rename across a crash.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return fsext.WriteFileAtomic(path, data, perm)
}

// AtomicWriteFile is atomicWriteFile for state files other packages keep
// next to the global config, such as the projects list.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
	return atomicWriteFile(path, data, perm)
}
