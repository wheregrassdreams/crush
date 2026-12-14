package fsext

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWriteFileAtomic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")

	require.NoError(t, WriteFileAtomic(path, []byte(`{"v":1}`), 0o600))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, `{"v":1}`, string(data))

	// The temporary file must be renamed, not left behind.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "test.json", entries[0].Name())

	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestWriteFileAtomicReplacesExistingFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"v":1}`), 0o600))

	require.NoError(t, WriteFileAtomic(path, []byte(`{"v":2}`), 0o600))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.JSONEq(t, `{"v":2}`, string(data))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// TestWriteFileAtomicSyncsBeforeRename proves the write path flushes the
// temporary file and then the parent directory. The hooks make the order
// observable without tracing syscalls or needing power-loss simulation.
func TestWriteFileAtomicSyncsBeforeRename(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")

	var calls []string
	syncFile := func(f *os.File) error {
		require.FileExists(t, f.Name(), "the temporary file exists while it is synced")
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist, "the destination must not exist before the rename")
		calls = append(calls, "file")
		return f.Sync()
	}
	syncDir := func(got string) error {
		require.Equal(t, dir, got)
		require.FileExists(t, path, "the destination exists before the directory is synced")
		calls = append(calls, "dir")
		return nil
	}

	require.NoError(t, writeFileAtomic(path, []byte(`{"v":1}`), 0o600, syncFile, syncDir))
	require.Equal(t, []string{"file", "dir"}, calls, "the file is synced before the rename and the directory after")
}

func TestWriteFileAtomicCleansUpOnFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	wantErr := errors.New("sync failed")

	err := writeFileAtomic(path, []byte(`{"v":1}`), 0o600,
		func(*os.File) error { return wantErr },
		func(string) error { return nil },
	)
	require.ErrorIs(t, err, wantErr)
	require.NoFileExists(t, path)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "a failed write must not leave a temporary file behind")
}

// TestWriteFileAtomicCleansUpOnRenameFailure proves that a failed rename
// leaves the previous snapshot intact, removes the temporary file, and does
// not touch the directory before the rename succeeds.
func TestWriteFileAtomicCleansUpOnRenameFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "test.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"v":1}`), 0o600))
	wantErr := errors.New("rename failed")
	dirSynced := false

	err := writeFileAtomicWithRename(path, []byte(`{"v":2}`), 0o600,
		(*os.File).Sync,
		func(string) error {
			dirSynced = true
			return nil
		},
		func(string, string) error { return wantErr },
	)
	require.ErrorIs(t, err, wantErr)
	require.False(t, dirSynced, "the directory is only synced after a successful rename")

	data, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.JSONEq(t, `{"v":1}`, string(data), "a failed rename leaves the previous snapshot intact")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "a failed rename must not leave a temporary file behind")
}
