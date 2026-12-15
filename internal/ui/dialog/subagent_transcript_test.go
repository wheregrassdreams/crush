package dialog

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

type subagentTranscriptDialogWorkspace struct {
	workspace.Workspace

	mu            sync.Mutex
	transcript    workspace.SubagentTranscript
	transcriptErr error
	interruptErr  error
	reads         []string
	interrupts    []string
}

func (w *subagentTranscriptDialogWorkspace) ReadSubagentTranscript(_ context.Context, parentSessionID, childSessionID string, afterSeq int64) (workspace.SubagentTranscript, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reads = append(w.reads, fmt.Sprintf("%s/%s@%d", parentSessionID, childSessionID, afterSeq))
	if w.transcriptErr != nil {
		return workspace.SubagentTranscript{}, w.transcriptErr
	}
	return w.transcript, nil
}

func (w *subagentTranscriptDialogWorkspace) PromptSubagent(context.Context, string, string, string) (string, error) {
	return "msg-test", nil
}

func (w *subagentTranscriptDialogWorkspace) InterruptSubagent(_ context.Context, childSessionID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.interrupts = append(w.interrupts, childSessionID)
	return w.interruptErr
}

var (
	_ workspace.SubagentTranscriptHost = (*subagentTranscriptDialogWorkspace)(nil)
	_ workspace.SubagentControlHost    = (*subagentTranscriptDialogWorkspace)(nil)
)

func newSubagentTranscriptDialog(t *testing.T) (*SubagentTranscript, *subagentTranscriptDialogWorkspace) {
	t.Helper()
	com := newHoverCommon()
	ws := &subagentTranscriptDialogWorkspace{}
	com.Workspace = ws
	subagent := workspace.Subagent{
		SessionID:         "child-1",
		Title:             "Explore parser",
		State:             workspace.SubagentWorking,
		CanReadTranscript: true,
		CanPrompt:         true,
		CanInterrupt:      true,
	}
	return NewSubagentTranscript(com, "parent-1", subagent), ws
}

func TestSubagentTranscriptDialogLoadsDisplaysScrollsInterruptsAndCloses(t *testing.T) {
	t.Parallel()

	d, ws := newSubagentTranscriptDialog(t)
	require.Equal(t, SubagentTranscriptID, d.ID())
	require.True(t, d.Loading())

	items := []workspace.SubagentTranscriptItem{
		{Kind: workspace.SubagentTranscriptUser, Title: "User", Text: "Find the parser"},
		{Kind: workspace.SubagentTranscriptAssistant, Title: "Subagent", Text: "Looking at internal/parser.go"},
		{Kind: workspace.SubagentTranscriptToolCall, Title: "Tool call: grep", ToolName: "grep", CallID: "call-1", Text: `{"pattern":"parse"}`},
		{Kind: workspace.SubagentTranscriptToolResult, Title: "Tool result: grep", ToolName: "grep", CallID: "call-1", Text: "parser.go:12"},
	}
	for i := 0; i < 30; i++ {
		items = append(items, workspace.SubagentTranscriptItem{
			Kind: workspace.SubagentTranscriptAssistant, Title: "Subagent", Text: fmt.Sprintf("detail line %02d", i),
		})
	}
	ws.transcript = workspace.SubagentTranscript{
		SessionID: "child-1", ParentSessionID: "parent-1", Cursor: 34,
		Items: items,
	}
	require.Nil(t, d.HandleMsg(d.Load()()))
	require.False(t, d.Loading())
	require.Contains(t, d.TranscriptText(), "Find the parser")
	require.Contains(t, d.TranscriptText(), "Tool call: grep")
	require.Contains(t, d.TranscriptText(), "parser.go:12")
	ws.mu.Lock()
	require.Equal(t, []string{"parent-1/child-1@0"}, ws.reads)
	ws.mu.Unlock()

	area := image.Rect(0, 0, 90, 26)
	scr := uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	text := screenText(scr)
	require.Contains(t, text, "Subagent Transcript")
	require.Contains(t, text, "Explore parser")
	require.Contains(t, text, "working")
	require.NotContains(t, text, "read-only")
	require.Contains(t, text, "Find the parser")
	require.NotContains(t, text, "detail line 29", "long transcript must start at the top")

	d.HandleMsg(common.CoalescedWheelMsg{Mouse: tea.Mouse{X: 10, Y: 10}, DeltaY: 1000})
	scr = uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	text = screenText(scr)
	require.Contains(t, text, "detail line 29")
	require.NotContains(t, text, "Find the parser")

	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyHome})
	require.Zero(t, d.scroll)
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnd})
	require.Equal(t, d.maxScroll, d.scroll)
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgUp})
	require.Less(t, d.scroll, d.maxScroll)

	// Prompting opens the follow-up dialog action without calling the
	// workspace from the transcript dialog itself.
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'p', Text: "p"})
	open, ok := action.(ActionOpenSubagentPrompt)
	require.True(t, ok)
	require.Equal(t, "parent-1", open.ParentSessionID)
	require.Equal(t, "child-1", open.Subagent.SessionID)

	// Interrupt requests the child interrupt and reports success.
	action = d.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
	cmd, ok := action.(ActionCmd)
	require.True(t, ok)
	info, ok := d.HandleMsg(cmd.Cmd()).(ActionCmd)
	require.True(t, ok)
	msg, ok := info.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, msg.Type)
	require.Contains(t, msg.Msg, "Interrupt requested")
	ws.mu.Lock()
	require.Equal(t, []string{"child-1"}, ws.interrupts)
	ws.mu.Unlock()

	// Refresh reloads from afterSeq zero.
	ws.mu.Lock()
	ws.transcript.Items = []workspace.SubagentTranscriptItem{
		{Kind: workspace.SubagentTranscriptAssistant, Title: "Subagent", Text: "fresh transcript"},
	}
	ws.mu.Unlock()
	action = d.HandleMsg(tea.KeyPressMsg{Code: 'r', Text: "r"})
	cmd, ok = action.(ActionCmd)
	require.True(t, ok)
	require.True(t, d.Loading())
	require.Nil(t, d.HandleMsg(cmd.Cmd()))
	require.False(t, d.Loading())
	require.Contains(t, d.TranscriptText(), "fresh transcript")
	ws.mu.Lock()
	require.Equal(t, []string{"parent-1/child-1@0", "parent-1/child-1@0"}, ws.reads)
	ws.mu.Unlock()

	require.IsType(t, ActionClose{}, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
	scr = uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	require.IsType(t, ActionClose{}, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))
}

func TestSubagentTranscriptDialogLoadErrorShowsInlineAndWarns(t *testing.T) {
	t.Parallel()

	d, ws := newSubagentTranscriptDialog(t)
	ws.transcriptErr = errors.New("rpc failed")
	action := d.HandleMsg(d.Load()())
	cmd, ok := action.(ActionCmd)
	require.True(t, ok)
	info, ok := cmd.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not load child transcript")
	require.Contains(t, d.ErrText(), "rpc failed")
	require.False(t, d.Loading())

	scr := uv.NewScreenBuffer(90, 26)
	d.Draw(scr, image.Rect(0, 0, 90, 26))
	require.Contains(t, screenText(scr), "rpc failed")
}

func TestSubagentTranscriptDialogWithoutInterruptCapabilityHidesControl(t *testing.T) {
	t.Parallel()

	d, ws := newSubagentTranscriptDialog(t)
	d.subagent.CanInterrupt = false
	var helpText strings.Builder
	for _, binding := range d.ShortHelp() {
		helpText.WriteString(binding.Help().Desc)
		helpText.WriteString(" ")
	}
	require.NotContains(t, helpText.String(), "interrupt")
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.Nil(t, action)
	ws.mu.Lock()
	require.Empty(t, ws.interrupts)
	ws.mu.Unlock()
}

func TestSubagentTranscriptDialogWithoutPromptCapabilityHidesPromptAndMarksReadOnly(t *testing.T) {
	t.Parallel()

	d, _ := newSubagentTranscriptDialog(t)
	d.subagent.CanPrompt = false
	d.subagent.CanInterrupt = false
	var helpText strings.Builder
	for _, binding := range d.ShortHelp() {
		helpText.WriteString(binding.Help().Desc)
		helpText.WriteString(" ")
	}
	require.NotContains(t, helpText.String(), "prompt")
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'p', Text: "p"}))
	scr := uv.NewScreenBuffer(90, 26)
	d.Draw(scr, image.Rect(0, 0, 90, 26))
	require.Contains(t, screenText(scr), "read-only")
}
