package model

import (
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// handleAgentExited surfaces an unexpected agent process exit as a persistent
// transcript notice plus an error status, and drops the memoized ready/busy
// state so the composer stops claiming the agent can accept prompts.
func (m *UI) handleAgentExited(exited workspace.AgentExited) []tea.Cmd {
	reason := "agent exited unexpectedly"
	if exited.Err != nil {
		if text := strings.TrimSpace(util.SanitizeLine(exited.Err.Error())); text != "" {
			reason = text
		}
	}
	if !strings.HasPrefix(strings.ToLower(reason), "agent exited") {
		reason = "agent exited: " + reason
	}
	text := reason + "\nIn-flight turns were stopped. Start a new crush session to reconnect."
	if len(exited.StderrTail) > 0 {
		last := strings.TrimSpace(util.SanitizeLine(exited.StderrTail[len(exited.StderrTail)-1]))
		if last != "" {
			text += "\nAgent stderr: " + last
		}
	}

	var cmds []tea.Cmd
	if m.chat != nil && m.com != nil && m.com.Styles != nil {
		m.chat.AppendMessages(chat.NewNoticeItem(m.com.Styles, text))
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
		m.invalidateFrames()
	}
	m.agentReady = false
	if m.pending.sessionID != "" {
		m.endPendingTurn(m.pending.sessionID)
	}
	m.clearTurnStalled("")
	m.invalidateBusyCaches()
	if cmd := m.dispatchBusyRefresh(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, util.ReportError(errors.New(text)))
	return cmds
}

// handleSessionWarning surfaces a non-fatal workspace warning through the
// existing status-bar warn path. When Notice is set the warning is also kept
// in the transcript, queued until its session is on screen.
func (m *UI) handleSessionWarning(warning workspace.SessionWarning) []tea.Cmd {
	text := util.SanitizeText(warning.Message)
	if text == "" {
		return nil
	}
	cmds := []tea.Cmd{util.ReportWarn(text)}
	if warning.Notice {
		m.queueOrAppendNotice(warning.SessionID, text)
	}
	return cmds
}

// queueOrAppendNotice puts a transcript notice on screen immediately when it
// belongs to the active session, otherwise queues it until that session loads.
// A warning with no session ID is queued for the next session to open.
func (m *UI) queueOrAppendNotice(sessionID, text string) {
	current := m.currentSessionID()
	if m.chat != nil && m.com != nil && m.com.Styles != nil && current != "" &&
		(sessionID == "" || sessionID == current) {
		m.chat.AppendMessages(chat.NewNoticeItem(m.com.Styles, text))
		if m.chat.Follow() {
			m.chat.ScrollToBottom()
		}
		m.invalidateFrames()
		return
	}
	if sessionID == "" {
		sessionID = ""
	}
	if m.pendingSessionNotices == nil {
		m.pendingSessionNotices = make(map[string][]string)
	}
	m.pendingSessionNotices[sessionID] = append(m.pendingSessionNotices[sessionID], text)
}

// flushPendingSessionNotices appends queued notices once sessionID is loaded,
// including global (empty-key) warnings that were emitted before a session
// existed.
func (m *UI) flushPendingSessionNotices(sessionID string) {
	if len(m.pendingSessionNotices) == 0 {
		return
	}
	texts := append([]string(nil), m.pendingSessionNotices[sessionID]...)
	texts = append(texts, m.pendingSessionNotices[""]...)
	delete(m.pendingSessionNotices, sessionID)
	delete(m.pendingSessionNotices, "")
	if len(texts) == 0 || m.chat == nil || m.com == nil || m.com.Styles == nil {
		return
	}
	for _, text := range texts {
		m.chat.AppendMessages(chat.NewNoticeItem(m.com.Styles, text))
	}
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	m.invalidateFrames()
}

// handlePermissionModeWarning reverts the cached permission mode to the mode
// the agent actually kept after a rejected switch, and shows the warning.
func (m *UI) handlePermissionModeWarning(warning workspace.PermissionModeWarning) []tea.Cmd {
	if m.sidebandPermissionPresetsActive() {
		// Sideband presets own the permission policy; derive presentation from
		// the current preset instead of an ACP mode warning that may carry
		// Sysadmin/YOLO local modes.
		m.syncSidebandPermissionPresentation()
	} else {
		m.permModeCache.set(warning.Kept)
		m.busyFetchGen++
		if m.com != nil && m.com.Styles != nil {
			m.setEditorPrompt(warning.Kept)
		}
	}
	m.invalidateFrames()
	text := util.SanitizeText(warning.Message)
	if text == "" {
		return nil
	}
	return []tea.Cmd{util.ReportWarn(text)}
}
