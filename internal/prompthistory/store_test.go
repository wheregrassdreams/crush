package prompthistory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStoreAppendAndRecent(t *testing.T) {
	t.Parallel()

	store := New(filepath.Join(t.TempDir(), "nested", "prompt_history.jsonl"))
	ctx := context.Background()

	require.NoError(t, store.Append(ctx, "first"))
	require.NoError(t, store.Append(ctx, "second"))
	require.NoError(t, store.Append(ctx, "third"))

	recent, err := store.Recent(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"third", "second", "first"}, recent)

	capped, err := store.Recent(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"third", "second"}, capped)

	// The file is created with owner-only permissions.
	info, err := os.Stat(store.path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestStoreMissingFileIsEmpty(t *testing.T) {
	t.Parallel()

	store := New(filepath.Join(t.TempDir(), "prompt_history.jsonl"))
	recent, err := store.Recent(context.Background(), 10)
	require.NoError(t, err)
	require.Empty(t, recent)
}

func TestStoreSkipsConsecutiveDuplicates(t *testing.T) {
	t.Parallel()

	store := New(filepath.Join(t.TempDir(), "prompt_history.jsonl"))
	ctx := context.Background()

	require.NoError(t, store.Append(ctx, "same"))
	require.NoError(t, store.Append(ctx, "same"))
	require.NoError(t, store.Append(ctx, "other"))
	require.NoError(t, store.Append(ctx, "same"))

	recent, err := store.Recent(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"same", "other", "same"}, recent)
}

func TestStoreIgnoresBlankPrompts(t *testing.T) {
	t.Parallel()

	store := New(filepath.Join(t.TempDir(), "prompt_history.jsonl"))
	require.NoError(t, store.Append(context.Background(), "  \n\t "))
	recent, err := store.Recent(context.Background(), 10)
	require.NoError(t, err)
	require.Empty(t, recent)
}

func TestStoreToleratesCorruptLines(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "prompt_history.jsonl")
	contents := strings.Join([]string{
		`{"t":1,"text":"first"}`,
		`{not json`,
		`{"t":2,"text":`,
		`{"t":3,"text":"second"}`,
		``,
		`{"t":4,"text":""}`,
		`{"t":5,"text":"third"}`,
	}, "\n") + "\n"
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	store := New(path)
	recent, err := store.Recent(context.Background(), 10)
	require.NoError(t, err)
	require.Equal(t, []string{"third", "second", "first"}, recent)
}

func TestStoreTrimKeepsNewestRecords(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "prompt_history.jsonl")
	var lines []string
	for i := range 300 {
		lines = append(lines, fmt.Sprintf(`{"t":%d,"text":"prompt-%03d-%s"}`, i, i, strings.Repeat("x", 1024)))
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))

	store := New(path)
	store.mu.Lock()
	require.NoError(t, store.trimLocked())
	store.mu.Unlock()

	recent, err := store.Recent(context.Background(), 1000)
	require.NoError(t, err)
	require.Len(t, recent, maxRecords)
	require.Equal(t, "prompt-299-"+strings.Repeat("x", 1024), recent[0])
	require.Equal(t, "prompt-100-"+strings.Repeat("x", 1024), recent[len(recent)-1])

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.LessOrEqual(t, info.Size(), int64(maxFileSize))
}

func TestStoreAppendCapsFileSize(t *testing.T) {
	t.Parallel()

	store := New(filepath.Join(t.TempDir(), "prompt_history.jsonl"))
	ctx := context.Background()
	text := strings.Repeat("y", 1024)
	for i := range 300 {
		require.NoError(t, store.Append(ctx, fmt.Sprintf("%s-%03d", text, i)))
	}

	info, err := os.Stat(store.path)
	require.NoError(t, err)
	require.LessOrEqual(t, info.Size(), int64(maxFileSize))

	recent, err := store.Recent(ctx, 1000)
	require.NoError(t, err)
	require.NotEmpty(t, recent)
	require.Contains(t, recent[0], "-299")
	// Every record is at least 1 KiB, so the size cap also bounds the count.
	require.LessOrEqual(t, len(recent), maxFileSize/1024)
}

func TestNilStoreIsSafe(t *testing.T) {
	t.Parallel()

	var store *Store
	require.NoError(t, store.Append(context.Background(), "prompt"))
	recent, err := store.Recent(context.Background(), 10)
	require.NoError(t, err)
	require.Empty(t, recent)
}

func TestStoreToleratesOversizedLine(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "prompt_history.jsonl")
	huge := `{"t":1,"text":"` + strings.Repeat("x", 128<<10) + `"}`
	contents := huge + "\n" + `{"t":2,"text":"after"}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))

	store := New(path)
	recent, err := store.Recent(context.Background(), 10)
	require.NoError(t, err)
	require.Len(t, recent, 2, "the line after an oversized one must still load")
	require.Equal(t, "after", recent[0])
	require.Equal(t, strings.Repeat("x", 128<<10), recent[1])
}
