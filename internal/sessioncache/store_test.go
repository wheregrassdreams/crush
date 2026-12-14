package sessioncache

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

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
