package workspace

import (
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
)

// newModifiedFilesWorkspace returns a minimal workspace with one assistant
// message, enough for applyToolCall to attach a tool call to.
func newModifiedFilesWorkspace(t *testing.T) *ACPWorkspace {
	t.Helper()
	w := &ACPWorkspace{
		cwd:      t.TempDir(),
		messages: map[string][]message.Message{},
		files:    map[string]map[string]modifiedFile{},
		events:   make(chan tea.Msg, 16),
	}
	w.messages["sess"] = []message.Message{{
		ID:        "assistant",
		Role:      message.Assistant,
		SessionID: "sess",
	}}
	return w
}

func TestACPWorkspaceModifiedFilesFromToolCall(t *testing.T) {
	t.Parallel()

	w := newModifiedFilesWorkspace(t)
	path := filepath.Join(w.cwd, "demo.txt")
	oldText := "before\n"

	w.applyToolCall("sess", &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-1",
		Title:      "Write demo.txt",
		Kind:       acpsdk.ToolKindEdit,
		Locations:  []acpsdk.ToolCallLocation{{Path: path}},
		Content: []acpsdk.ToolCallContent{{
			Diff: &acpsdk.ToolCallContentDiff{
				Path:    path,
				OldText: &oldText,
				NewText: "after\n",
			},
		}},
	}, true)

	changes := w.FileChanges("sess")
	require.Len(t, changes, 1)
	require.Equal(t, path, changes[0].Path)
	require.Equal(t, "before\n", changes[0].OldText)
	require.Equal(t, "after\n", changes[0].NewText)
	require.Equal(t, "edit", changes[0].Kind)

	// The UI is told to refresh its copy from the capability. The tool-call
	// message event comes first, so drain until the file event arrives.
	var update FileChangesUpdate
	found := false
	for !found {
		select {
		case msg := <-w.events:
			update, found = msg.(FileChangesUpdate)
		default:
			t.Fatal("no modified-file event was emitted")
		}
	}
	require.Equal(t, "sess", update.SessionID)
}

func TestACPWorkspaceModifiedFileUpdateReplacesEntry(t *testing.T) {
	t.Parallel()

	w := newModifiedFilesWorkspace(t)
	path := filepath.Join(w.cwd, "demo.txt")
	oldText := "before\n"

	w.applyToolCall("sess", &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-1",
		Kind:       acpsdk.ToolKindEdit,
		Locations:  []acpsdk.ToolCallLocation{{Path: path}},
	}, true)
	require.Len(t, w.FileChanges("sess"), 1)

	w.applyToolCallUpdate("sess", &acpsdk.SessionToolCallUpdate{
		ToolCallId: "call-1",
		Kind:       acpsdk.PatchSet(acpsdk.ToolKindEdit),
		Locations:  acpsdk.PatchSet([]acpsdk.ToolCallLocation{{Path: path}}),
		Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{{
			Diff: &acpsdk.ToolCallContentDiff{
				Path:    path,
				OldText: &oldText,
				NewText: "after\n",
			},
		}}),
	}, true)

	changes := w.FileChanges("sess")
	require.Len(t, changes, 1, "the same path must update, not duplicate")
	require.Equal(t, "before\n", changes[0].OldText)
	require.Equal(t, "after\n", changes[0].NewText)
}

func TestACPWorkspaceModifiedFilesIgnoreReads(t *testing.T) {
	t.Parallel()

	w := newModifiedFilesWorkspace(t)
	readPath := filepath.Join(w.cwd, "read.txt")

	w.applyToolCall("sess", &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-read",
		Kind:       acpsdk.ToolKindRead,
		Locations:  []acpsdk.ToolCallLocation{{Path: readPath}},
	}, true)
	require.Empty(t, w.FileChanges("sess"), "a read is not a modification")

	// A relative location resolves against the workspace directory.
	w.applyToolCall("sess", &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-edit",
		Kind:       acpsdk.ToolKindEdit,
		Locations:  []acpsdk.ToolCallLocation{{Path: "relative.txt"}},
	}, true)
	changes := w.FileChanges("sess")
	require.Len(t, changes, 1)
	require.Equal(t, filepath.Join(w.cwd, "relative.txt"), changes[0].Path)
}

func TestACPWorkspaceModifiedFilesIgnoreReplay(t *testing.T) {
	t.Parallel()

	w := newModifiedFilesWorkspace(t)
	path := filepath.Join(w.cwd, "replayed.txt")

	// Replay updates are applied silently; session/load carries no
	// tool-call history, so they must not seed the modified-file list.
	w.applyToolCall("sess", &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-replay",
		Kind:       acpsdk.ToolKindEdit,
		Locations:  []acpsdk.ToolCallLocation{{Path: path}},
	}, false)
	require.Empty(t, w.FileChanges("sess"))
}

// TestACPWorkspaceModifiedFilesEmptyAfterLoad proves that resuming a session
// through session/load starts with no modified files: the protocol replays no
// tool-call history, so anything else would be invented.
func TestACPWorkspaceModifiedFilesEmptyAfterLoad(t *testing.T) {
	w, ctx := startACPWorkspace(t)

	sess, err := w.CreateSession(ctx, "")
	require.NoError(t, err)

	w.mu.Lock()
	w.messages[sess.ID] = []message.Message{{
		ID:        "assistant",
		Role:      message.Assistant,
		SessionID: sess.ID,
	}}
	w.mu.Unlock()

	path := filepath.Join(w.cwd, "demo.txt")
	w.applyToolCall(sess.ID, &acpsdk.SessionUpdateToolCall{
		ToolCallId: "call-1",
		Kind:       acpsdk.ToolKindEdit,
		Locations:  []acpsdk.ToolCallLocation{{Path: path}},
	}, true)
	require.NotEmpty(t, w.FileChanges(sess.ID))

	// Drop the local cache as a fresh process would, then let session/load
	// rebuild the transcript.
	w.mu.Lock()
	w.loaded[sess.ID] = false
	w.messages[sess.ID] = nil
	w.mu.Unlock()

	_, err = w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	require.Empty(t, w.FileChanges(sess.ID), "a resumed session has no tool-call history")
}
