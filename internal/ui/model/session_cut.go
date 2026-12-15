package model

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// sessionCutMsg carries the result of a Fork here or Rewind here request.
// The update loop reports failures without switching sessions and, on
// success, loads the returned branch session off the Update goroutine. For a
// rewind it also remembers the prompt to restore once the branch has loaded.
type sessionCutMsg struct {
	fork            bool
	sourceSessionID string
	session         *session.Session
	prompt          string
	err             error
}

// prepareSessionCut validates the shared preconditions for Fork here and
// Rewind here and returns the capability host plus the active source session
// ID. Both actions are blocked with a clear warning while the agent is busy:
// cutting a session mid-turn would race the in-flight turn on the source
// agent, and cancelling first would mutate the source session the user was
// told stays untouched. Unsupported or missing hosts stay discoverable in
// the menu and warn here instead of failing silently.
func (m *UI) prepareSessionCut(messageID string, rewind bool) (workspace.SessionCutHost, string, tea.Cmd) {
	if !m.hasSession() {
		if rewind {
			return nil, "", util.ReportWarn("No active session to rewind.")
		}
		return nil, "", util.ReportWarn("No active session to fork from.")
	}
	if strings.TrimSpace(messageID) == "" {
		if rewind {
			return nil, "", util.ReportWarn("No user message selected to rewind to.")
		}
		return nil, "", util.ReportWarn("No user message selected to fork from.")
	}
	host, ok := m.com.Workspace.(workspace.SessionCutHost)
	if !ok {
		if rewind {
			return nil, "", util.ReportWarn("This workspace does not support rewinding sessions to a message.")
		}
		return nil, "", util.ReportWarn("This workspace does not support forking sessions from a message.")
	}
	if !host.CanCutSession() {
		if rewind {
			return nil, "", util.ReportWarn("The connected agent does not support rewinding sessions to a message.")
		}
		return nil, "", util.ReportWarn("The connected agent does not support forking sessions from a message.")
	}
	if m.isAgentBusy() {
		if rewind {
			return nil, "", util.ReportWarn("Agent is busy, please wait before rewinding.")
		}
		return nil, "", util.ReportWarn("Agent is busy, please wait before forking from a message.")
	}
	return host, m.session.ID, nil
}

// forkSessionFromMessage asks the SessionCutHost to create a new session
// through the selected user message inclusive. The host call runs in a
// tea.Cmd; the source session stays active until the new session loads.
func (m *UI) forkSessionFromMessage(messageID, _ string) tea.Cmd {
	host, sessionID, warn := m.prepareSessionCut(messageID, false)
	if warn != nil {
		return warn
	}
	return func() tea.Msg {
		forked, err := host.ForkSessionFrom(context.Background(), sessionID, messageID)
		if err != nil {
			return sessionCutMsg{fork: true, sourceSessionID: sessionID, err: err}
		}
		return sessionCutMsg{fork: true, sourceSessionID: sessionID, session: &forked}
	}
}

// requestRewindSessionTo opens the confirmation dialog for rewinding. Nothing
// is cut until the user explicitly confirms; cancelling dismisses the dialog
// and leaves the active session and composer untouched.
func (m *UI) requestRewindSessionTo(messageID, prompt string) tea.Cmd {
	_, sessionID, warn := m.prepareSessionCut(messageID, true)
	if warn != nil {
		return warn
	}
	m.clearChatHover()
	m.dialog.CloseDialog(dialog.RewindConfirmID)
	m.dialog.OpenDialog(dialog.NewRewindConfirm(m.com, sessionID, messageID, prompt))
	m.invalidateFrames()
	return nil
}

// rewindSessionTo runs a confirmed rewind. It revalidates the target and
// capability because time passed while the confirmation dialog was open, then
// asks the SessionCutHost for the new branch in a tea.Cmd.
func (m *UI) rewindSessionTo(action dialog.ActionConfirmRewind) tea.Cmd {
	if !m.hasSession() || m.session.ID != action.SessionID {
		return util.ReportWarn("The active session changed; rewind was cancelled.")
	}
	host, _, warn := m.prepareSessionCut(action.MessageID, true)
	if warn != nil {
		return warn
	}
	sessionID := action.SessionID
	messageID := action.MessageID
	snapshot := action.Prompt
	return func() tea.Msg {
		branch, restored, err := host.RewindSessionTo(context.Background(), sessionID, messageID)
		if err != nil {
			return sessionCutMsg{fork: false, sourceSessionID: sessionID, err: err}
		}
		// Prefer the backend's canonical prompt text, falling back to the
		// menu-open snapshot when it returns none.
		if strings.TrimSpace(restored) == "" {
			restored = snapshot
		}
		return sessionCutMsg{
			fork:            false,
			sourceSessionID: sessionID,
			session:         &branch,
			prompt:          restored,
		}
	}
}

// handleSessionCut applies a fork/rewind result. Failures and bad backend
// results warn while leaving the original session active. A rewind stores
// the prompt to restore only after the branch session finishes loading.
func (m *UI) handleSessionCut(msg sessionCutMsg) []tea.Cmd {
	if msg.err != nil {
		if msg.fork {
			return []tea.Cmd{util.ReportWarn(fmt.Sprintf("Could not fork session from message: %v", msg.err))}
		}
		return []tea.Cmd{util.ReportWarn(fmt.Sprintf("Could not rewind session to message: %v", msg.err))}
	}
	if msg.session == nil || msg.session.ID == "" {
		if msg.fork {
			return []tea.Cmd{util.ReportWarn("The agent returned no forked session.")}
		}
		return []tea.Cmd{util.ReportWarn("The agent returned no rewound session.")}
	}
	if msg.session.ID == msg.sourceSessionID {
		return []tea.Cmd{util.ReportWarn("The agent returned the source session instead of a new branch.")}
	}
	if !msg.fork {
		m.pendingRewindPrompt = msg.prompt
		m.pendingRewindSessionID = msg.session.ID
	}
	return []tea.Cmd{m.beginSessionLoad(msg.session.ID)}
}

// clearPendingRewindPrompt drops a prompt that was waiting for a branch
// session load, so a later unrelated session never receives it.
func (m *UI) clearPendingRewindPrompt() {
	m.pendingRewindPrompt = ""
	m.pendingRewindSessionID = ""
}

// restoreRewindPrompt puts the selected prompt into the composer for editing.
// It replaces the draft and focuses the editor but never sends the prompt.
func (m *UI) restoreRewindPrompt(prompt string) tea.Cmd {
	if prompt == "" {
		return nil
	}
	prevHeight := m.textarea.Height()
	m.textarea.SetValue(prompt)
	m.textarea.MoveToEnd()
	m.syncBangModeFromTextarea()
	m.focus = uiFocusEditor
	if m.chat != nil {
		m.chat.Blur()
	}
	m.invalidateFrames()
	return tea.Batch(m.textarea.Focus(), m.handleTextareaHeightChange(prevHeight))
}
