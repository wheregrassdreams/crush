package model

import (
	"context"
	"fmt"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

type transcriptSidebarWorkspace struct {
	*testWorkspace

	mu            sync.Mutex
	subagents     []workspace.Subagent
	transcript    workspace.SubagentTranscript
	transcriptErr error
	reads         []string
	interrupts    []string
}

func (w *transcriptSidebarWorkspace) Subagents(string) []workspace.Subagent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]workspace.Subagent(nil), w.subagents...)
}

func (w *transcriptSidebarWorkspace) ReadSubagentTranscript(_ context.Context, parentSessionID, childSessionID string, afterSeq int64) (workspace.SubagentTranscript, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads = append(w.reads, fmt.Sprintf("%s/%s@%d", parentSessionID, childSessionID, afterSeq))
	if w.transcriptErr != nil {
		return workspace.SubagentTranscript{}, w.transcriptErr
	}
	return w.transcript, nil
}

func (w *transcriptSidebarWorkspace) PromptSubagent(context.Context, string, string, string) (string, error) {
	return "msg-test", nil
}

func (w *transcriptSidebarWorkspace) InterruptSubagent(_ context.Context, childSessionID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.interrupts = append(w.interrupts, childSessionID)
	return nil
}

var (
	_ workspace.SubagentHost           = (*transcriptSidebarWorkspace)(nil)
	_ workspace.SubagentTranscriptHost = (*transcriptSidebarWorkspace)(nil)
	_ workspace.SubagentControlHost    = (*transcriptSidebarWorkspace)(nil)
)

func newTranscriptSidebarUI(t *testing.T, subs ...workspace.Subagent) (*UI, *transcriptSidebarWorkspace) {
	t.Helper()
	ws := &transcriptSidebarWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}},
		subagents:     subs,
		transcript: workspace.SubagentTranscript{
			SessionID:       "child-1",
			ParentSessionID: "parent",
			Cursor:          4,
			Items: []workspace.SubagentTranscriptItem{
				{Kind: workspace.SubagentTranscriptUser, Title: "User", Text: "Find the parser"},
				{Kind: workspace.SubagentTranscriptAssistant, Title: "Subagent", Text: "Parser is in internal/parser.go"},
				{Kind: workspace.SubagentTranscriptToolCall, Title: "Tool call: grep", ToolName: "grep", CallID: "call-1", Text: `{"pattern":"parse"}`},
				{Kind: workspace.SubagentTranscriptToolResult, Title: "Tool result: grep", ToolName: "grep", CallID: "call-1", Text: "parser.go:12"},
			},
		},
	}
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "parent", Title: "Parent"}
	u.sessionSubagents = u.loadSessionSubagents("parent")
	u.mouseHover = true
	u.focus = uiFocusSidebar
	u.updateLayoutAndSize()
	_ = u.View()
	return u, ws
}

func TestSidebarSubagentClickOpensSidebandTranscriptViewer(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{{
		SessionID:         "child-1",
		Title:             "Explore parser",
		State:             workspace.SubagentWorking,
		CanReadTranscript: true,
		CanInterrupt:      true,
	}}
	u, ws := newTranscriptSidebarUI(t, subs...)
	require.Contains(t, u.sidebarContent, "Explore parser")
	area := sidebarArea(t, u, 0)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.False(t, u.loadingSession, "sideband transcripts must not use the ACP session load path")
	require.Equal(t, "parent", u.session.ID, "clicking a child must not replace the active session")
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID))
	dlg, ok := u.dialog.Dialog(dialog.SubagentTranscriptID).(*dialog.SubagentTranscript)
	require.True(t, ok)
	require.True(t, dlg.Loading())
	ws.mu.Lock()
	require.Empty(t, ws.reads, "Update must not block on the transcript RPC")
	ws.mu.Unlock()

	msgs := collectLeafMsgs(cmd)
	require.Len(t, msgs, 1)
	_, _ = u.Update(msgs[0])
	require.False(t, dlg.Loading())
	text := dlg.TranscriptText()
	require.Contains(t, text, "Find the parser")
	require.Contains(t, text, "Parser is in internal/parser.go")
	require.Contains(t, text, "Tool call: grep")
	require.Contains(t, text, "parser.go:12")
	ws.mu.Lock()
	require.Equal(t, []string{"parent/child-1@0"}, ws.reads)
	ws.mu.Unlock()

	// The viewer can request an interrupt for the child.
	_, cmd = u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.NotNil(t, cmd)
	info := util.InfoMsg{}
	foundInfo := false
	for _, leaf := range batchLeaves(cmd) {
		msg := leaf()
		if msg == nil {
			continue
		}
		_, next := u.Update(msg)
		for _, nested := range batchLeaves(next) {
			if m := nested(); m != nil {
				if i, ok := m.(util.InfoMsg); ok {
					info = i
					foundInfo = true
				}
			}
		}
		if i, ok := msg.(util.InfoMsg); ok {
			info = i
			foundInfo = true
		}
	}
	require.True(t, foundInfo, "interrupt should report a status message")
	require.Equal(t, util.InfoTypeInfo, info.Type)
	require.Contains(t, info.Msg, "Interrupt requested")
	ws.mu.Lock()
	require.Equal(t, []string{"child-1"}, ws.interrupts)
	ws.mu.Unlock()

	// Escape closes the viewer and leaves the parent session active.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.False(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID))
	require.Equal(t, "parent", u.session.ID)
}

func TestSidebarSubagentUpdateRefreshesRowsForTranscriptChildren(t *testing.T) {
	t.Parallel()

	u, ws := newTranscriptSidebarUI(t, workspace.Subagent{
		SessionID: "child-1", Title: "First child", State: workspace.SubagentWorking,
	})
	require.Len(t, u.sessionSubagents, 1)

	ws.mu.Lock()
	ws.subagents = []workspace.Subagent{
		{SessionID: "child-1", Title: "First child", State: workspace.SubagentWorking, CanReadTranscript: true},
		{SessionID: "child-2", Title: "Second child", State: workspace.SubagentIdle, CanReadTranscript: true},
	}
	ws.mu.Unlock()
	_, _ = u.Update(workspace.SubagentsUpdate{SessionID: "parent"})
	require.Len(t, u.sessionSubagents, 2)
	require.True(t, u.sessionSubagents[1].CanReadTranscript)
	_ = u.View()
	require.Contains(t, u.sidebarContent, "Second child")

	// Updates for another session do not alter the visible child list.
	_, _ = u.Update(workspace.SubagentsUpdate{SessionID: "other"})
	require.Len(t, u.sessionSubagents, 2)
}

func TestSidebarSubagentClicksFallBackToACPLoadWithoutTranscriptCapability(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{{
		SessionID: "acp-child",
		Title:     "ACP child",
		State:     workspace.SubagentIdle,
	}}
	u, ws := newTranscriptSidebarUI(t, subs...)
	area := sidebarArea(t, u, 0)

	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.False(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID))
	require.True(t, u.loadingSession, "ACP children keep the session load path")
	require.Equal(t, "acp-child", u.loadingSessionID)
	ws.mu.Lock()
	require.Empty(t, ws.reads)
	ws.mu.Unlock()
}
