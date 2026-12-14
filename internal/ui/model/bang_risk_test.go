package model

import (
	"context"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/bang"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// shellRecordingWorkspace records `!` commands instead of running them.
type shellRecordingWorkspace struct {
	*countingWorkspace
	commands []string
}

func (w *shellRecordingWorkspace) AgentRunShellCommand(
	_ context.Context, _ string, command string, _ int, _ func(string),
) (workspace.ShellCommandResponse, error) {
	w.commands = append(w.commands, command)
	return workspace.ShellCommandResponse{Output: "ran\n"}, nil
}

// newShellUI builds the same minimal chat model as newBusyUI for a
// workspace that records shell commands.
func newShellUI(ws workspace.Workspace) *UI {
	com := common.DefaultCommon(ws)
	return &UI{
		com:         com,
		status:      NewStatus(com, nil),
		chat:        NewChat(com, config.ScrollbarDefault),
		textarea:    textarea.New(),
		state:       uiChat,
		focus:       uiFocusEditor,
		width:       140,
		height:      45,
		session:     &session.Session{ID: "s1"},
		keyMap:      DefaultKeyMap(),
		dialog:      dialog.NewOverlay(),
		attachments: attachments.New(nil, attachments.Keymap{}),
	}
}

// typeBangText feeds s to the focused editor one key at a time, the way
// the TUI sees it.
func typeBangText(u *UI, s string) {
	for _, r := range s {
		u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// runCommandTree executes a tea command tree and waits for every leaf,
// collecting their messages. It is for commands known to be quick (no
// ticks); leaves run concurrently because a streaming reader blocks
// until the shell command closes its channel.
func runCommandTree(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()

	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		msgs []tea.Msg
	)
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := c()
			switch m := msg.(type) {
			case tea.BatchMsg:
				for _, sub := range m {
					run(sub)
				}
			default:
				if msg != nil {
					mu.Lock()
					msgs = append(msgs, msg)
					mu.Unlock()
				}
			}
		}()
	}

	run(cmd)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("bang command tree did not finish")
	}
	return msgs
}

// TestBangRiskWarningLive covers the advisory strip during typing: it
// appears for a dangerous command, grows the editor by one row, clears
// when the editor empties, and never shows outside bang mode.
func TestBangRiskWarningLive(t *testing.T) {
	t.Parallel()

	u := newBusyUI(&countingWorkspace{ready: true})
	u.textarea.Focus()

	// Entering bang mode with nothing typed is safe.
	typeBangText(u, "!")
	require.True(t, u.bangMode)
	u.updateLayoutAndSize()
	require.Equal(t, bang.RiskSafe, u.bangRisk.Level)
	safeHeight := u.layout.editor.Dy()
	require.NotContains(t, ansi.Strip(u.renderEditorView(120)), "WARNING")
	require.NotContains(t, ansi.Strip(u.renderEditorView(120)), "DANGER")

	// Typing a destructive command raises the strip while typing.
	typeBangText(u, "rm -rf /")
	require.Equal(t, bang.RiskDangerous, u.bangRisk.Level)
	editor := ansi.Strip(u.renderEditorView(120))
	require.Contains(t, editor, "DANGER")
	require.Contains(t, editor, "system or home path")
	require.Equal(t, safeHeight+1, u.layout.editor.Dy(),
		"the strip must reserve a row in the editor layout")

	// Emptying the editor clears it again.
	u.textarea.SetValue("")
	u.Update(plainMsg{})
	require.Equal(t, bang.RiskSafe, u.bangRisk.Level)
	editor = ansi.Strip(u.renderEditorView(120))
	require.NotContains(t, editor, "DANGER")
	require.NotContains(t, editor, "WARNING")
	require.Equal(t, safeHeight, u.layout.editor.Dy())

	// A safe command shows nothing even in bang mode.
	u.textarea.SetValue("ls -la")
	u.Update(plainMsg{})
	require.Equal(t, bang.RiskSafe, u.bangRisk.Level)
	require.NotContains(t, ansi.Strip(u.renderEditorView(120)), "WARNING")

	// The same text outside bang mode is never flagged.
	u.bangMode = false
	u.textarea.SetValue("rm -rf /")
	u.Update(plainMsg{})
	require.Equal(t, bang.RiskSafe, u.bangRisk.Level)
	editor = ansi.Strip(u.renderEditorView(120))
	require.NotContains(t, editor, "DANGER")
	require.NotContains(t, editor, "WARNING")
}

// TestBangRiskWarningLevel checks the lower-severity strip.
func TestBangRiskWarningLevel(t *testing.T) {
	t.Parallel()

	u := newBusyUI(&countingWorkspace{ready: true})
	u.textarea.Focus()

	typeBangText(u, "!git clean -f")
	require.Equal(t, bang.RiskWarning, u.bangRisk.Level)
	editor := ansi.Strip(u.renderEditorView(120))
	require.Contains(t, editor, "WARNING")
	require.Contains(t, editor, "untracked")
}

// TestBangRiskSubmitStillRuns proves the strip is advisory only: Enter
// on a flagged command clears bang mode and runs the command unchanged.
func TestBangRiskSubmitStillRuns(t *testing.T) {
	t.Parallel()

	ws := &shellRecordingWorkspace{
		countingWorkspace: &countingWorkspace{ready: true},
	}
	u := newShellUI(ws)
	u.textarea.Focus()

	typeBangText(u, "!rm -rf /tmp/bang-scratch")
	require.True(t, u.bangMode)
	require.NotEqual(t, bang.RiskSafe, u.bangRisk.Level)

	cmd := u.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.False(t, u.bangMode, "submission must leave bang mode")

	// The deferred refresh in Update also clears the strip.
	u.refreshBangRisk()
	require.Equal(t, bang.RiskSafe, u.bangRisk.Level)
	require.NotContains(t, ansi.Strip(u.renderEditorView(120)), "WARNING")

	// The command was queued exactly as typed, not blocked or escaped.
	require.Len(t, transcriptIDs(u), 1, "a pending shell item must be shown")
	runCommandTree(t, cmd)
	require.Equal(t, []string{"rm -rf /tmp/bang-scratch"}, ws.commands)
}

// TestBangRiskStripKeepsComposerAligned pins the row the strip inserts in
// the editor so the composer's pointer and caret mapping still land on the
// textarea rather than one row above it.
func TestBangRiskStripKeepsComposerAligned(t *testing.T) {
	t.Parallel()

	u := newComposerMouseTestUI(t, "echo hi\nrm -rf /")
	u.bangMode = true
	u.refreshBangRisk()
	u.updateLayoutAndSize()
	u.registerMouseRegions(image.Rect(0, 0, u.width, u.height))
	require.Equal(t, bang.RiskDangerous, u.bangRisk.Level)

	lines := strings.Split(ansi.Strip(u.renderEditorView(u.layout.editor.Dx())), "\n")
	first := -1
	for i, line := range lines {
		if strings.Contains(line, "echo hi") {
			first = i
			break
		}
	}
	require.Equal(t, u.editorAttachmentsHeight()+u.bangWarningHeight(), first,
		"the textarea must start below the attachments row and the strip")

	u.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: u.layout.editor.Min.X + 3, Y: u.layout.editor.Min.Y + first})
	require.NotNil(t, u.textarea.Cursor())
	require.Equal(t, 0, u.textarea.Cursor().Position.Y,
		"a click on the first painted textarea row must land on the first buffer row")
}

// TestBangRiskPatternsInComposer checks every destructive pattern the
// analyzer is expected to flag appears in the live composer strip with the
// right severity label, and that benign commands show no warning at all.
func TestBangRiskPatternsInComposer(t *testing.T) {
	t.Parallel()

	flagged := []struct {
		name    string
		command string
		level   bang.Risk
		label   string
		reason  string
	}{
		{name: "rm recursive root", command: "rm -rf /", level: bang.RiskDangerous, label: "DANGER", reason: "system or home path"},
		{name: "rm recursive scoped", command: "rm -rf ./build", level: bang.RiskWarning, label: "WARNING", reason: "recursively"},
		{name: "git reset hard", command: "git reset --hard", level: bang.RiskDangerous, label: "DANGER", reason: "git reset --hard"},
		{name: "git push force", command: "git push --force", level: bang.RiskDangerous, label: "DANGER", reason: "remote history"},
		{name: "mkfs", command: "mkfs.ext4 /dev/sda1", level: bang.RiskDangerous, label: "DANGER", reason: "mkfs"},
		{name: "dd of device", command: "dd if=/dev/zero of=/dev/sda", level: bang.RiskDangerous, label: "DANGER", reason: "dd"},
		{name: "chmod recursive 777 root", command: "chmod -R 777 /", level: bang.RiskDangerous, label: "DANGER", reason: "world-writable"},
		{name: "truncate passwd", command: "echo x > /etc/passwd", level: bang.RiskDangerous, label: "DANGER", reason: "system path"},
	}
	for _, tc := range flagged {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u := newBusyUI(&countingWorkspace{ready: true})
			u.textarea.Focus()
			typeBangText(u, "!"+tc.command)
			require.Equal(t, tc.level, u.bangRisk.Level)
			editor := ansi.Strip(u.renderEditorView(160))
			require.Contains(t, editor, tc.label)
			require.Contains(t, editor, tc.reason)
		})
	}

	benign := []string{
		"rm notes.txt",
		"git reset --soft HEAD~1",
		"git push origin main",
		"dd if=image.bin bs=4k",
		"chmod 644 notes.txt",
		"echo hi > notes.txt",
		`git commit -m "git push --force and git reset --hard"`,
	}
	for _, command := range benign {
		t.Run("benign "+command, func(t *testing.T) {
			t.Parallel()
			u := newBusyUI(&countingWorkspace{ready: true})
			u.textarea.Focus()
			typeBangText(u, "!"+command)
			require.Equal(t, bang.RiskSafe, u.bangRisk.Level, "Assess(%q)", command)
			editor := ansi.Strip(u.renderEditorView(160))
			require.NotContains(t, editor, "DANGER")
			require.NotContains(t, editor, "WARNING")
		})
	}
}
