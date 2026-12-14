package config

import "github.com/charmbracelet/crush/internal/fsext"

// readFile is os.ReadFile, retried while Windows briefly locks the file
// (another writer's rename, antivirus, the search indexer). Read any file
// written with atomicWriteFile through it.
func readFile(path string) ([]byte, error) {
	return fsext.ReadFile(path)
}
