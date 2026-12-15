package model

import (
	"context"
	"image"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

type sidebandCommandWorkspace struct {
	testWorkspace
	merged          []workspace.AgentCommand
	sideband        []workspace.AgentCommand
	executeCalls    []string
	executeLines    []string
	executeRes      workspace.CommandResult
	executeErr      error
	executeDeadline time.Time
}

func (w *sidebandCommandWorkspace) AgentQueuedPrompts(string) int { return 0 }
func (w *sidebandCommandWorkspace) AgentQueuedPromptsList(string) []string {
	return nil
}
func (w *sidebandCommandWorkspace) AgentCancel(string)     {}
func (w *sidebandCommandWorkspace) AgentClearQueue(string) {}

func (w *sidebandCommandWorkspace) Commands(string) []workspace.AgentCommand {
	return w.merged
}

func (w *sidebandCommandWorkspace) SidebandCommands(string) []workspace.AgentCommand {
	return w.sideband
}

func (w *sidebandCommandWorkspace) ExecuteCommand(ctx context.Context, _ string, line string) (workspace.CommandResult, error) {
	w.executeCalls = append(w.executeCalls, line)
	if deadline, ok := ctx.Deadline(); ok {
		w.executeDeadline = deadline
	}
	if w.executeErr != nil {
		return workspace.CommandResult{}, w.executeErr
	}
	return w.executeRes, nil
}

func (w *sidebandCommandWorkspace) Resolve(action workspace.Action) (workspace.Strategy, error) {
	return w.ResolveForSession(action, "")
}

func (w *sidebandCommandWorkspace) ResolveForSession(action workspace.Action, _ string) (workspace.Strategy, error) {
	if action == workspace.ActionCompact {
		for _, cmd := range w.sideband {
			if strings.EqualFold(strings.TrimSpace(cmd.Name), "compact") {
				return workspace.Strategy{Kind: workspace.StrategyCompactCommand, Command: cmd.Name}, nil
			}
		}
		for _, cmd := range w.merged {
			if strings.EqualFold(strings.TrimSpace(cmd.Name), "compact") {
				return workspace.Strategy{Kind: workspace.StrategyCompactCommand, Command: cmd.Name}, nil
			}
		}
	}
	return workspace.Strategy{}, &capability.UnavailableError{
		Capability: string(action),
		Observation: capability.Observation{
			State:  capability.Unknown,
			Source: capability.SourceDefault,
			Reason: "not available in test",
		},
	}
}

// acpOnlyCommandWorkspace exposes ACP commands without the sideband command
// host capability, exercising the fallback path.
type acpOnlyCommandWorkspace struct {
	testWorkspace
	commands []workspace.AgentCommand
}

func (w *acpOnlyCommandWorkspace) AgentQueuedPrompts(string) int { return 0 }
func (w *acpOnlyCommandWorkspace) AgentQueuedPromptsList(string) []string {
	return nil
}
func (w *acpOnlyCommandWorkspace) AgentCancel(string)     {}
func (w *acpOnlyCommandWorkspace) AgentClearQueue(string) {}

func (w *acpOnlyCommandWorkspace) Commands(string) []workspace.AgentCommand {
	return w.commands
}

func newSidebandCommandUI(ws workspace.Workspace) *UI {
	sty := styles.CharmtonePantera()
	com := &common.Common{Workspace: ws, Styles: &sty}
	u := &UI{
		com:         com,
		status:      NewStatus(com, nil),
		chat:        NewChat(com, config.ScrollbarDefault),
		textarea:    textarea.New(),
		state:       uiChat,
		focus:       uiFocusEditor,
		width:       140,
		height:      45,
		session:     sessionForTest("s1"),
		keyMap:      DefaultKeyMap(),
		dialog:      dialog.NewOverlay(),
		attachments: attachments.New(nil, attachments.Keymap{}),
		agentReady:  true,
	}
	u.textarea.Focus()
	return u
}

// submitSidebandCommand drives a composer submit and returns any status
// messages produced by the result handler.
func submitSidebandCommand(t *testing.T, u *UI, value string) []util.InfoMsg {
	t.Helper()
	u.textarea.SetValue(value)
	cmd := pressEnter(t, u)
	var infos []util.InfoMsg
	var feed func(tea.Cmd)
	feed = func(c tea.Cmd) {
		for _, leaf := range batchLeaves(c) {
			msg := leaf()
			if msg == nil {
				continue
			}
			switch m := msg.(type) {
			case sidebandCommandResultMsg:
				_, next := u.Update(m)
				feed(next)
			case util.InfoMsg:
				infos = append(infos, m)
				_, _ = u.Update(m)
			}
		}
	}
	feed(cmd)
	return infos
}

func TestCommandsPaletteShowsSidebandCommands(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}},
		merged: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation", Hint: "<instructions>"},
			{Name: "permission", Description: "Switch the permission preset", Hint: "<preset>"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation", Hint: "<instructions>"},
			{Name: "permission", Description: "Switch the permission preset", Hint: "<preset>"},
		},
	}
	u := &UI{
		com:    &common.Common{Workspace: ws, Styles: &sty},
		dialog: dialog.NewOverlay(),
	}
	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)

	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "/compact")
	require.Contains(t, rendered, "Compact the conversation · <instructions>")
	require.Contains(t, rendered, "/permission")
	require.Contains(t, rendered, "Switch the permission preset · <preset>")
}

func TestSidebandCommandSlashSubmitExecutesWithoutPrompt(t *testing.T) {
	t.Parallel()

	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "permission", Description: "Switch preset", Hint: "<preset>"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "permission", Description: "Switch preset", Hint: "<preset>"},
		},
		executeRes: workspace.CommandResult{
			Matched:   true,
			CommandID: "cmd-1",
			Kind:      "success",
			Text:      "preset workspace-write",
		},
	}
	u := newSidebandCommandUI(ws)

	infos := submitSidebandCommand(t, u, "/permission workspace-write")
	require.Equal(t, []string{"/permission workspace-write"}, ws.executeCalls)
	require.Empty(t, ws.runPrompts, "a sideband command must not be sent as an ACP prompt")
	require.Empty(t, u.textarea.Value(), "the submitted slash line clears the composer")

	texts := collectNoticeTexts(u)
	require.Len(t, texts, 1)
	require.Contains(t, texts[0], "/permission")
	require.Contains(t, texts[0], "preset workspace-write")
	for i := range u.chat.Len() {
		_, isNotice := u.chat.MessageItemAt(i).(*chat.NoticeItem)
		require.True(t, isNotice, "sideband command output is a local notice, not an assistant turn")
	}
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeInfo, infos[0].Type)
	require.Contains(t, infos[0].Msg, "preset workspace-write")
}

func TestSidebandCommandUnknownSlashStillPrompts(t *testing.T) {
	t.Parallel()

	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
	}
	u := newSidebandCommandUI(ws)

	_ = submitSidebandCommand(t, u, "/unknown please answer")
	require.Empty(t, ws.executeCalls, "unknown slash text must not be sent to commands.execute")
	require.Equal(t, []string{"/unknown please answer"}, ws.runPrompts)
}

func TestSidebandCommandErrorRendersNoticeAndStatus(t *testing.T) {
	t.Parallel()

	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "permission", Description: "Switch preset"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "permission", Description: "Switch preset"},
		},
		executeRes: workspace.CommandResult{
			Matched: true,
			Kind:    "error",
			Text:    "unknown preset",
		},
	}
	u := newSidebandCommandUI(ws)

	infos := submitSidebandCommand(t, u, "/permission broken")
	require.Equal(t, []string{"/permission broken"}, ws.executeCalls)
	require.Empty(t, ws.runPrompts)
	texts := collectNoticeTexts(u)
	require.Len(t, texts, 1)
	require.Contains(t, texts[0], "failed")
	require.Contains(t, texts[0], "unknown preset")
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeError, infos[0].Type)
	require.Contains(t, infos[0].Msg, "unknown preset")

	ws.executeErr = context.DeadlineExceeded
	infos = submitSidebandCommand(t, u, "/permission timeout")
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeError, infos[0].Type)
	require.Contains(t, infos[0].Msg, "failed")
}

func TestSidebandAbsentFallsBackToPrompt(t *testing.T) {
	t.Parallel()

	ws := &acpOnlyCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		commands: []workspace.AgentCommand{
			{Name: "compact", Description: "ACP compact"},
		},
	}
	u := newSidebandCommandUI(ws)

	_ = submitSidebandCommand(t, u, "/compact")
	require.Equal(t, []string{"/compact"}, ws.runPrompts,
		"without sideband commands the slash line keeps normal prompt semantics")
}

func TestCompactConversationExecutesSidebandCompact(t *testing.T) {
	t.Parallel()

	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		executeRes: workspace.CommandResult{
			Matched:   true,
			CommandID: "cmd-compact",
			Kind:      "success",
			Text:      "compacted",
		},
	}
	u := newSidebandCommandUI(ws)

	cmd := u.compactConversation()
	require.NotNil(t, cmd)
	require.Empty(t, u.textarea.Value(), "sideband compact executes instead of only inserting text")
	msg, ok := cmd().(sidebandCommandResultMsg)
	require.True(t, ok, "Compact Conversation must execute through sideband, got %T", msg)
	require.Equal(t, []string{"/compact"}, ws.executeCalls)
	require.Empty(t, ws.runPrompts)
	_, next := u.Update(msg)
	for _, leaf := range batchLeaves(next) {
		if info, ok := leaf().(util.InfoMsg); ok {
			require.Equal(t, util.InfoTypeInfo, info.Type)
			require.Contains(t, info.Msg, "compacted")
		}
	}
	texts := collectNoticeTexts(u)
	require.Len(t, texts, 1)
	require.Contains(t, texts[0], "compacted")
}

func TestSidebandCommandUsesLongBoundedTimeout(t *testing.T) {
	t.Parallel()

	ws := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		executeRes: workspace.CommandResult{
			Matched:   true,
			CommandID: "cmd-compact",
			Kind:      "success",
			Text:      "compacted",
		},
	}
	u := newSidebandCommandUI(ws)
	infos := submitSidebandCommand(t, u, "/compact")
	require.NotEmpty(t, infos)
	require.Equal(t, []string{"/compact"}, ws.executeCalls)
	require.False(t, ws.executeDeadline.IsZero(),
		"commands.execute must use a bounded caller deadline")
	require.WithinDuration(t, time.Now().Add(sidebandCommandTimeout), ws.executeDeadline, 5*time.Second)

	compactWS := &sidebandCommandWorkspace{
		testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		merged: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		sideband: []workspace.AgentCommand{
			{Name: "compact", Description: "Compact the conversation"},
		},
		executeRes: workspace.CommandResult{
			Matched:   true,
			CommandID: "cmd-compact",
			Kind:      "success",
			Text:      "compacted",
		},
	}
	compactUI := newSidebandCommandUI(compactWS)
	cmd := compactUI.compactConversation()
	require.NotNil(t, cmd)
	msg, ok := cmd().(sidebandCommandResultMsg)
	require.True(t, ok, "Compact Conversation must execute through sideband, got %T", msg)
	require.Equal(t, []string{"/compact"}, compactWS.executeCalls)
	require.False(t, compactWS.executeDeadline.IsZero(),
		"compact commands.execute must use a bounded caller deadline")
	require.WithinDuration(t, time.Now().Add(sidebandCommandTimeout), compactWS.executeDeadline, 5*time.Second)
}
