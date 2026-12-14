package sessioncache

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/lock"
	"github.com/charmbracelet/crush/internal/message"
)

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	want := []message.Message{
		{
			ID:        "user-1",
			Role:      message.User,
			SessionID: "sess",
			CreatedAt: 10,
			UpdatedAt: 11,
			Parts: []message.ContentPart{
				message.TextContent{Text: "hello", Hidden: false},
				message.BinaryContent{Path: "image.png", MIMEType: "image/png", Data: []byte{1, 2, 3}},
			},
		},
		{
			ID:               "assistant-1",
			Role:             message.Assistant,
			SessionID:        "sess",
			Model:            "model-id",
			ModelName:        "Model Name",
			Provider:         "provider",
			CreatedAt:        12,
			UpdatedAt:        13,
			IsSummaryMessage: true,
			PrismModelID:     "prism-id",
			PrismModelName:   "Prism",
			Parts: []message.ContentPart{
				message.ReasoningContent{Thinking: "thinking", StartedAt: 20, FinishedAt: 21},
				message.TextContent{Text: "answer"},
				message.ToolCall{
					ID:          "call-1",
					Name:        "bash",
					Input:       `{"command":"ls"}`,
					Finished:    true,
					StartedAtMs: 30,
				},
				message.ToolResult{
					ToolCallID:   "call-1",
					Name:         "bash",
					Content:      "file.txt\n",
					IsError:      false,
					FinishedAtMs: 31,
				},
				message.Finish{Reason: message.FinishReasonEndTurn, Time: 32},
				message.ShellCommand{Command: "pwd", Output: "/tmp", ExitCode: 0},
				message.ImageURLContent{URL: "https://example.test/a.png", Detail: "high"},
			},
		},
	}

	require.NoError(t, store.Save("sess", want))
	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestStoreMissingIsEmpty(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	got, err := store.Load("absent")
	require.NoError(t, err)
	require.Empty(t, got)

	// A nil store is a no-op, which keeps tests and cache-less workspaces
	// from needing a branch at every call site.
	var disabled *Store
	require.NoError(t, disabled.Save("sess", []message.Message{{ID: "m"}}))
	got, err = disabled.Load("sess")
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, disabled.Delete("sess"))
}

func TestStoreCorruptSnapshotIsReported(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	path := store.path("sess")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"session_id":"sess","messages":[`), 0o600))

	got, err := store.Load("sess")
	require.ErrorIs(t, err, ErrCorrupt)
	require.Empty(t, got)

	// A snapshot for another session is not silently reused. This also
	// guards against a hash collision after the file name was shortened.
	require.NoError(t, store.Save("other", []message.Message{{ID: "m", Role: message.User}}))
	data, err := os.ReadFile(store.path("other"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(store.path("sess"), data, 0o600))
	got, err = store.Load("sess")
	require.ErrorIs(t, err, ErrCorrupt)
	require.Empty(t, got)
}

func TestStoreDropsOldestMessages(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	total := maxMessages + 7
	msgs := make([]message.Message, total)
	for i := range msgs {
		msgs[i] = message.Message{
			ID:        fmt.Sprintf("msg-%d", i),
			Role:      message.User,
			SessionID: "sess",
			Parts:     []message.ContentPart{message.TextContent{Text: fmt.Sprintf("message %d", i)}},
		}
	}
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, maxMessages)
	require.Equal(t, "msg-7", got[0].ID, "the oldest messages are dropped")
	require.Equal(t, fmt.Sprintf("msg-%d", total-1), got[len(got)-1].ID)
}

func TestStoreDeleteRemovesSnapshot(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", []message.Message{{ID: "m", Role: message.User}}))
	require.NoError(t, store.Delete("sess"))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Empty(t, got)

	// Deleting a missing snapshot is not an error.
	require.NoError(t, store.Delete("sess"))
}

func TestStoreDoesNotPersistReplaySignatures(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	msgs := []message.Message{{
		ID:   "assistant-1",
		Role: message.Assistant,
		Parts: []message.ContentPart{message.ReasoningContent{
			Thinking:         "visible thought",
			Signature:        "provider-signature",
			ThoughtSignature: "thought-signature",
			ToolID:           "tool-id",
			ResponsesData:    []byte(`{"secret":true}`),
		}},
	}}
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Len(t, got, 1)
	reasoning := got[0].ReasoningContent()
	require.Equal(t, "visible thought", reasoning.Thinking)
	require.Empty(t, reasoning.Signature)
	require.Empty(t, reasoning.ThoughtSignature)
	require.Empty(t, reasoning.ToolID)
	require.Nil(t, reasoning.ResponsesData)
}

func TestStoreSaveIsDurableAndLeavesNoTempFiles(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())
	require.NoError(t, store.Save("sess", []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}))

	// The temporary file is renamed into place; a stale .tmp would mean a
	// crash could have orphaned a partial snapshot.
	entries, err := os.ReadDir(store.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, hashID("sess")+".json", entries[0].Name())
	require.NotContains(t, entries[0].Name(), ".tmp")

	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.dir)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "the cache directory stays private")

		info, err = os.Stat(store.path("sess"))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the snapshot stays private")
	}
}

// TestStoreSaveFailsAndRecovers simulates an unwritable cache without needing
// root: the data directory is a regular file, so creating session_history
// fails with ENOTDIR. Removing the blocker makes the next save succeed, which
// is the recovery path the workspace retry loop relies on.
func TestStoreSaveFailsAndRecovers(t *testing.T) {
	t.Parallel()

	dataDir := filepath.Join(t.TempDir(), "data")
	require.NoError(t, os.WriteFile(dataDir, []byte("not a directory"), 0o600))
	store := New(dataDir)

	msgs := []message.Message{{
		ID:        "msg-1",
		Role:      message.User,
		SessionID: "sess",
		Parts:     []message.ContentPart{message.TextContent{Text: "hello"}},
	}}
	require.Error(t, store.Save("sess", msgs))

	require.NoError(t, os.Remove(dataDir))
	require.NoError(t, store.Save("sess", msgs))

	got, err := store.Load("sess")
	require.NoError(t, err)
	require.Equal(t, msgs, got)

	entries, err := os.ReadDir(store.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, hashID("sess")+".json", entries[0].Name())
}

// TestTryLockIsPerSession checks the single-writer building block: a second
// attempt on the same session contends, a different session is independent,
// and releasing lets a later attempt through. Lock files persist by design.
func TestTryLockIsPerSession(t *testing.T) {
	t.Parallel()

	store := New(t.TempDir())

	release, err := store.TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)

	_, err = store.TryLock("sess")
	require.ErrorIs(t, err, lock.ErrContended)

	// Different sessions use different lock files and do not contend.
	otherRelease, err := store.TryLock("other")
	require.NoError(t, err)
	otherRelease()

	lockPath := filepath.Join(store.dir, hashID("sess")+".lock")
	require.FileExists(t, lockPath, "the lock file is created next to the snapshot")

	release()
	require.FileExists(t, lockPath, "lock files persist after release; they are never unlinked")

	thirdRelease, err := store.TryLock("sess")
	require.NoError(t, err, "release must let a later lock attempt succeed")
	thirdRelease()
	require.FileExists(t, lockPath)
}

// TestTryLockNilStore checks that a disabled store still yields a usable
// no-op release, so callers never branch on cache presence.
func TestTryLockNilStore(t *testing.T) {
	t.Parallel()

	var disabled *Store
	release, err := disabled.TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)
	release()

	release, err = New("").TryLock("sess")
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
}
