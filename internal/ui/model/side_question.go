package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// sideQuestionTimeout bounds one auxiliary btw.ask round trip. Side
// questions run an LLM call, so the bound is generous while the UI keeps
// processing main-turn events.
var sideQuestionTimeout = 5 * time.Minute

// sideQuestionCancelTimeout bounds the best-effort btw.cancel call.
var sideQuestionCancelTimeout = 10 * time.Second

// btwInflight identifies the one side-question request currently awaited for
// a session. Results with a different request id are discarded.
type btwInflight struct {
	sessionID string
	requestID string
	question  string
}

// sideQuestionResultMsg carries the outcome of an off-thread btw.ask call.
type sideQuestionResultMsg struct {
	sessionID string
	requestID string
	question  string
	answer    string
	err       error
}

// sideQuestionCancelMsg reports the best-effort btw.cancel outcome. It is not
// surfaced as a main transcript message.
type sideQuestionCancelMsg struct {
	sessionID string
	requestID string
	err       error
}

func sideQuestionErrorText(err error) string {
	if err == nil {
		return ""
	}
	if rpcErrorDataCode(err) == "CANCELLED" || errors.Is(err, context.Canceled) {
		return "Side question was canceled."
	}
	if errors.Is(err, sideband.ErrFeatureUnavailable) || rpcErrorDataCode(err) == "FEATURE_UNAVAILABLE" {
		return "Side questions (BTW) are not available right now."
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sideband.ErrRequestTimeout) {
		return "Side question timed out. Try again."
	}
	return util.FormatError(err)
}

func (m *UI) sideQuestionHost() (workspace.SideQuestionHost, bool) {
	if m.com == nil || m.com.Workspace == nil || !m.hasSession() {
		return nil, false
	}
	host, ok := m.com.Workspace.(workspace.SideQuestionHost)
	if !ok || !host.SideQuestionAvailable() {
		return nil, false
	}
	return host, true
}

// openSideQuestionPanel opens or focuses the native BTW panel, retaining the
// session's completed side thread in UI memory. A non-empty question starts a
// request immediately; an empty question just opens/focuses the input.
func (m *UI) openSideQuestionPanel(initialQuestion string) tea.Cmd {
	sessionID := m.currentSessionID()
	if sessionID == "" {
		return util.ReportWarn("No active session for a side question.")
	}
	if _, ok := m.sideQuestionHost(); !ok {
		return util.ReportWarn("Side questions (BTW) are not available for this session.")
	}
	d, ok := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	if !ok || d == nil {
		var turns []workspace.SideQuestionTurn
		if m.btwThreads != nil {
			turns = m.btwThreads[sessionID]
		}
		d = dialog.NewSideQuestion(m.com, sessionID, turns)
		m.dialog.OpenDialog(d)
	} else {
		m.dialog.BringToFront(dialog.SideQuestionID)
	}
	m.invalidateFrames()

	question := strings.TrimSpace(initialQuestion)
	if question == "" || d.Loading() {
		return nil
	}
	history := dialog.SideQuestionHistory(d.Turns())
	return m.startSideQuestionRequest(d, sessionID, question, history)
}

func (m *UI) startSideQuestionRequest(d *dialog.SideQuestion, sessionID, question string, history []workspace.SideQuestionTurn) tea.Cmd {
	d.SetPending(question)
	m.btwRequestSeq++
	requestID := fmt.Sprintf("btw-%d", m.btwRequestSeq)
	m.btwInflight = &btwInflight{
		sessionID: sessionID,
		requestID: requestID,
		question:  question,
	}
	tick := d.StartSpinner()
	cmd := m.sideQuestionAskCmd(m.com.Workspace, sessionID, question, history, requestID)
	return tea.Batch(tick, cmd)
}

func (m *UI) sideQuestionAskCmd(ws workspace.Workspace, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) tea.Cmd {
	return func() tea.Msg {
		msg := sideQuestionResultMsg{
			sessionID: sessionID,
			requestID: requestID,
			question:  question,
		}
		host, ok := ws.(workspace.SideQuestionHost)
		if !ok || !host.SideQuestionAvailable() {
			msg.err = fmt.Errorf("%w: side questions are not available", sideband.ErrFeatureUnavailable)
			return msg
		}
		copied := append([]workspace.SideQuestionTurn(nil), history...)
		ctx, cancel := context.WithTimeout(context.Background(), sideQuestionTimeout)
		defer cancel()
		msg.answer, msg.err = host.AskSideQuestion(ctx, sessionID, question, copied, requestID)
		return msg
	}
}

func (m *UI) persistBtwThread(sessionID string, d *dialog.SideQuestion) {
	if sessionID == "" || d == nil {
		return
	}
	turns := d.Turns()
	if len(turns) == 0 {
		delete(m.btwThreads, sessionID)
		return
	}
	if m.btwThreads == nil {
		m.btwThreads = make(map[string][]workspace.SideQuestionTurn)
	}
	m.btwThreads[sessionID] = turns
}

// handleSideQuestionResult applies one completed btw.ask result to the open
// panel. Late results after cancel, close or a session switch are discarded.
func (m *UI) handleSideQuestionResult(msg sideQuestionResultMsg) tea.Cmd {
	if msg.sessionID == "" || msg.sessionID != m.currentSessionID() {
		return nil
	}
	if m.btwInflight == nil || m.btwInflight.requestID != msg.requestID ||
		m.btwInflight.sessionID != msg.sessionID {
		return nil
	}
	m.btwInflight = nil
	d, ok := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	if !ok || d == nil || d.SessionID() != msg.sessionID {
		// Panel closed or switched while the request ran: discard.
		return nil
	}
	if msg.err != nil {
		d.SetError(sideQuestionErrorText(msg.err))
	} else {
		d.SetAnswer(msg.question, msg.answer)
	}
	m.persistBtwThread(msg.sessionID, d)
	m.invalidateFrames()
	return nil
}

func (m *UI) cancelBtwInflight() tea.Cmd {
	inflight := m.btwInflight
	m.btwInflight = nil
	if inflight == nil || inflight.requestID == "" {
		return nil
	}
	ws := m.com.Workspace
	sessionID, requestID := inflight.sessionID, inflight.requestID
	return func() tea.Msg {
		msg := sideQuestionCancelMsg{sessionID: sessionID, requestID: requestID}
		host, ok := ws.(workspace.SideQuestionHost)
		if !ok {
			return msg
		}
		ctx, cancel := context.WithTimeout(context.Background(), sideQuestionCancelTimeout)
		defer cancel()
		_, msg.err = host.CancelSideQuestion(ctx, sessionID, requestID)
		return msg
	}
}

// cancelSideQuestion cancels the in-flight request from the panel, keeping the
// panel open with the question restored for editing.
func (m *UI) cancelSideQuestion() tea.Cmd {
	if d, ok := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion); ok && d != nil {
		if d.Loading() {
			d.CancelPending()
		}
		m.persistBtwThread(d.SessionID(), d)
		m.invalidateFrames()
	}
	return m.cancelBtwInflight()
}

// insertSideAnswer closes the BTW panel and inserts the latest answer into
// the main composer at the caret without sending it, preserving any draft.
func (m *UI) insertSideAnswer(text string) tea.Cmd {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if d, ok := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion); ok && d != nil {
		m.persistBtwThread(d.SessionID(), d)
		m.dialog.CloseDialog(dialog.SideQuestionID)
	}
	prevHeight := m.textarea.Height()
	m.textarea.InsertString(text)
	m.syncBangModeFromTextarea()
	m.focus = uiFocusEditor
	if m.chat != nil {
		m.chat.Blur()
	}
	m.invalidateFrames()
	return tea.Batch(m.textarea.Focus(), m.handleTextareaHeightChange(prevHeight))
}

// resetSideQuestionForSessionSwitch cancels any in-flight request and closes
// the panel, preserving the completed side thread in UI memory.
func (m *UI) resetSideQuestionForSessionSwitch() tea.Cmd {
	if m.dialog != nil {
		if d, ok := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion); ok && d != nil {
			m.persistBtwThread(d.SessionID(), d)
			m.dialog.CloseDialog(dialog.SideQuestionID)
		}
	}
	return m.cancelBtwInflight()
}

// handleNativeSlashAlias intercepts typed /recap and /btw before sideband and
// agent command handling, so native features win over any same-named agent
// slash command. When the host is unavailable the alias warns clearly and is
// still not sent to the agent.
func (m *UI) handleNativeSlashAlias(value string) (tea.Cmd, bool) {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "/") {
		return nil, false
	}
	rest := strings.TrimPrefix(trimmed, "/")
	name := rest
	args := ""
	if idx := strings.IndexFunc(rest, unicode.IsSpace); idx >= 0 {
		name = rest[:idx]
		args = strings.TrimSpace(rest[idx:])
	}
	switch strings.ToLower(name) {
	case "recap":
		if _, ok := m.recapHost(); ok {
			return m.openRecapDialog(), true
		}
		return util.ReportWarn("Recap is not available for this session."), true
	case "btw":
		if _, ok := m.sideQuestionHost(); ok {
			return m.openSideQuestionPanel(args), true
		}
		return util.ReportWarn("Side questions (BTW) are not available for this session."), true
	}
	return nil, false
}

// copySideAnswer copies a side-thread answer to the clipboard.
func (m *UI) copySideAnswer(text string) tea.Cmd {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return common.CopyToClipboard(text, "Answer copied to clipboard")
}
