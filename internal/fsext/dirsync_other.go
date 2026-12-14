//go:build !unix

package fsext

// syncDir is a no-op on platforms that do not expose directory fsync, such
// as Windows. The file content is flushed before the rename and the rename is
// still atomic; only the directory entry itself is not separately forced.
func syncDir(string) error { return nil }
