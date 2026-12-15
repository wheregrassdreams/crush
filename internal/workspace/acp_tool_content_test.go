package workspace

import (
	"encoding/json"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/message"
)

// newToolContentWorkspace returns a minimal workspace with one assistant
// message and the maps file-change tracking and update emission need.
func newToolContentWorkspace(t *testing.T) *ACPWorkspace {
	t.Helper()
	return &ACPWorkspace{
		cwd:    t.TempDir(),
		files:  map[string]map[string]modifiedFile{},
		replay: map[string]bool{},
		events: make(chan tea.Msg, 64),
		messages: map[string][]message.Message{
			"sess": {{
				ID:        "assistant",
				Role:      message.Assistant,
				SessionID: "sess",
				Parts:     []message.ContentPart{message.TextContent{Text: "I'll inspect"}},
			}},
		},
	}
}

// toolContentBlock wraps a standard content block as tool-call content.
func toolContentBlock(block acpsdk.ContentBlock) acpsdk.ToolCallContent {
	return acpsdk.ToolCallContent{
		Content: &acpsdk.ToolCallContentContent{
			Type:    "content",
			Content: block,
		},
	}
}

// textToolCallUpdate builds a tool_call_update with a status and text blocks.
func textToolCallUpdate(id string, status acpsdk.ToolCallStatus, statusSet bool, text string) acpsdk.SessionUpdate {
	update := &acpsdk.SessionToolCallUpdate{
		ToolCallId: acpsdk.ToolCallId(id),
		Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{
			toolContentBlock(acpsdk.TextBlock(text)),
		}),
	}
	if statusSet {
		update.Status = acpsdk.PatchSet(status)
	}
	return acpsdk.SessionUpdate{ToolCallUpdate: update}
}

// TestACPWorkspaceToolCallUpdateFoldsDSHContentBlocks covers the DSH shape:
// tool_call_update carries standard text content blocks instead of RawOutput.
// The result must be non-empty and carry the blocks in order.
func TestACPWorkspaceToolCallUpdateFoldsDSHContentBlocks(t *testing.T) {
	t.Parallel()

	w := newToolContentWorkspace(t)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	w.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "call-1",
		Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusCompleted),
		Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{
			toolContentBlock(acpsdk.TextBlock("first line")),
			toolContentBlock(acpsdk.ImageBlock(testImagePNG, "image/png")),
			toolContentBlock(acpsdk.TextBlock("second line")),
		}),
	}}, true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 1)
	calls := msgs[0].ToolCalls()
	require.Len(t, calls, 1)
	require.True(t, calls[0].Finished)

	results := msgs[0].ToolResults()
	require.Len(t, results, 1)
	require.Equal(t, "call-1", results[0].ToolCallID)
	require.Equal(t, "Bash", results[0].Name)
	require.Equal(t, "first line\n[Image: image/png]\nsecond line", results[0].Content)
	require.False(t, results[0].IsError)
	require.NotZero(t, results[0].FinishedAtMs)
}

// TestACPWorkspaceToolCallUpdateReusesResult covers streaming/multi-update
// agents: one result part is updated in place, Finished follows terminal
// status only, and repeated updates never duplicate the result.
func TestACPWorkspaceToolCallUpdateReusesResult(t *testing.T) {
	t.Parallel()

	w := newToolContentWorkspace(t)
	w.applyUpdate("sess", toolCallStart("call-1"), true)

	w.applyUpdate("sess", textToolCallUpdate("call-1", acpsdk.ToolCallStatusInProgress, true, "partial"), true)
	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs, 1)
	require.Len(t, msgs[0].ToolResults(), 1)
	require.Equal(t, "partial", msgs[0].ToolResults()[0].Content)
	require.False(t, msgs[0].ToolCalls()[0].Finished, "in_progress must not finish the call")
	require.Zero(t, msgs[0].ToolResults()[0].FinishedAtMs)

	w.applyUpdate("sess", textToolCallUpdate("call-1", acpsdk.ToolCallStatusCompleted, true, "final"), true)
	msgs = snapshotMessages(w, "sess")
	require.Len(t, msgs[0].ToolResults(), 1, "the result must be updated in place")
	require.Equal(t, "final", msgs[0].ToolResults()[0].Content)
	require.True(t, msgs[0].ToolCalls()[0].Finished)
	finishedAt := msgs[0].ToolResults()[0].FinishedAtMs
	require.NotZero(t, finishedAt)

	// A later status-only update must keep the content and still not
	// create another result part.
	w.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "call-1",
		Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusCompleted),
	}}, true)
	msgs = snapshotMessages(w, "sess")
	require.Len(t, msgs[0].ToolResults(), 1)
	require.Equal(t, "final", msgs[0].ToolResults()[0].Content)
	require.Equal(t, finishedAt, msgs[0].ToolResults()[0].FinishedAtMs)
}

// TestACPWorkspaceToolCallUpdateStatusMapping checks terminal and non-terminal
// status handling, including the cancelled spellings agents use.
func TestACPWorkspaceToolCallUpdateStatusMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   acpsdk.ToolCallStatus
		finished bool
		isError  bool
	}{
		{"pending", acpsdk.ToolCallStatusPending, false, false},
		{"in progress", acpsdk.ToolCallStatusInProgress, false, false},
		{"completed", acpsdk.ToolCallStatusCompleted, true, false},
		{"failed", acpsdk.ToolCallStatusFailed, true, true},
		{"cancelled", acpsdk.ToolCallStatus("cancelled"), true, true},
		{"canceled", acpsdk.ToolCallStatus("canceled"), true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newToolContentWorkspace(t)
			w.applyUpdate("sess", toolCallStart("call-1"), true)
			w.applyUpdate("sess", textToolCallUpdate("call-1", tt.status, true, "output"), true)

			msgs := snapshotMessages(w, "sess")
			require.Len(t, msgs, 1)
			require.Equal(t, tt.finished, msgs[0].ToolCalls()[0].Finished)
			require.Len(t, msgs[0].ToolResults(), 1)
			result := msgs[0].ToolResults()[0]
			require.Equal(t, tt.isError, result.IsError)
			require.Equal(t, "output", result.Content)
			if tt.finished {
				require.NotZero(t, result.FinishedAtMs)
			} else {
				require.Zero(t, result.FinishedAtMs)
			}
		})
	}

	t.Run("cancelled without content", func(t *testing.T) {
		t.Parallel()

		w := newToolContentWorkspace(t)
		w.applyUpdate("sess", toolCallStart("call-1"), true)
		w.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "call-1",
			Status:     acpsdk.PatchSet(acpsdk.ToolCallStatus("cancelled")),
		}}, true)

		msgs := snapshotMessages(w, "sess")
		require.Equal(t, "User cancelled", msgs[0].ToolResults()[0].Content)
		require.True(t, msgs[0].ToolResults()[0].IsError)
	})
}

// TestACPWorkspaceToolCallUpdateRawOutputFallback keeps the older agents'
// RawOutput path working and prefers it over content blocks when both arrive.
func TestACPWorkspaceToolCallUpdateRawOutputFallback(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`"raw output"`)
	w := newToolContentWorkspace(t)
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	w.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "call-1",
		Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusCompleted),
		RawOutput:  acpsdk.PatchSet(raw),
		Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{
			toolContentBlock(acpsdk.TextBlock("block output")),
		}),
	}}, true)

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs[0].ToolResults(), 1)
	require.Equal(t, string(raw), msgs[0].ToolResults()[0].Content)
	require.True(t, msgs[0].ToolCalls()[0].Finished)

	// A status-less update with RawOutput is the legacy final form.
	legacy := newToolContentWorkspace(t)
	legacy.applyUpdate("sess", toolCallStart("call-2"), true)
	legacy.applyUpdate("sess", toolCallFinish("call-2"), true)
	msgs = snapshotMessages(legacy, "sess")
	require.Len(t, msgs[0].ToolResults(), 1)
	require.Equal(t, `"file"`, msgs[0].ToolResults()[0].Content)
	require.True(t, msgs[0].ToolCalls()[0].Finished)
}

// TestACPWorkspaceToolCallUpdateDiffAndImageContent covers mixed content:
// diff and image blocks must not panic and must not drop the surrounding text
// or the diff path.
func TestACPWorkspaceToolCallUpdateDiffAndImageContent(t *testing.T) {
	t.Parallel()

	w := newToolContentWorkspace(t)
	diffPath := filepath.Join(w.cwd, "demo.go")
	oldText := "old\n"
	w.applyUpdate("sess", toolCallStart("call-1"), true)
	require.NotPanics(t, func() {
		w.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "call-1",
			Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusCompleted),
			Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{
				toolContentBlock(acpsdk.TextBlock("head")),
				toolContentBlock(acpsdk.ImageBlock("not-valid-base64!!", "image/png")),
				{Diff: &acpsdk.ToolCallContentDiff{
					Path:    diffPath,
					OldText: &oldText,
					NewText: "new\n",
				}},
				toolContentBlock(acpsdk.TextBlock("tail")),
			}),
		}}, true)
	})

	msgs := snapshotMessages(w, "sess")
	require.Len(t, msgs[0].ToolResults(), 1)
	content := msgs[0].ToolResults()[0].Content
	require.Contains(t, content, "head")
	require.Contains(t, content, "tail")
	require.Contains(t, content, "[Image: image/png]")
	require.Contains(t, content, diffPath)

	changes := w.FileChanges("sess")
	require.Len(t, changes, 1)
	require.Equal(t, diffPath, changes[0].Path)

	// Empty and nil content collections must be handled safely.
	empty := newToolContentWorkspace(t)
	empty.applyUpdate("sess", toolCallStart("call-3"), true)
	require.NotPanics(t, func() {
		empty.applyUpdate("sess", acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
			ToolCallId: "call-3",
			Status:     acpsdk.PatchSet(acpsdk.ToolCallStatusCompleted),
			Content:    acpsdk.PatchSet([]acpsdk.ToolCallContent{}),
		}}, true)
	})
	msgs = snapshotMessages(empty, "sess")
	require.Len(t, msgs[0].ToolResults(), 1)
	require.Empty(t, msgs[0].ToolResults()[0].Content)
	require.True(t, msgs[0].ToolCalls()[0].Finished)
}
