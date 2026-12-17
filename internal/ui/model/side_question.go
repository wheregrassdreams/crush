package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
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

// sideQuestionPanel returns the live BTW state object, whichever surface
// (dock or overlay) currently presents it.
func (m *UI) sideQuestionPanel() *dialog.SideQuestion {
	if m.btwPanel != nil {
		return m.btwPanel
	}
	if m.dialog == nil {
		return nil
	}
	d, _ := m.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	return d
}

// btwDockAvailable reports whether the terminal can host the right dock
// without squeezing the chat below a useful width. The dock reuses the
// sidebar slot (31-32 columns), so the existing compact breakpoint already
// leaves the chat comfortably wide.
func (m *UI) btwDockAvailable() bool {
	return m.state == uiChat && m.hasSession() && !m.forceCompactMode &&
		m.width >= compactModeWidthBreakpoint &&
		m.height >= compactModeHeightBreakpoint
}

// btwDockVisible reports whether the panel is rendered as the right dock.
func (m *UI) btwDockVisible() bool {
	return m.btwDock && m.btwPanel != nil && m.state == uiChat && !m.isCompact
}

// btwSceneVisible reports whether the dock is expanded into the full-screen
// reading scene.
func (m *UI) btwSceneVisible() bool {
	return m.btwDockVisible() && m.btwFullscreen
}

// focusBtwDock gives the dock keyboard focus, remembering where focus should
// return when it closes.
func (m *UI) focusBtwDock() tea.Cmd {
	if !m.btwDockVisible() {
		return nil
	}
	switch m.focus {
	case uiFocusEditor, uiFocusMain, uiFocusSidebar:
		m.btwReturnFocus = m.focus
	}
	m.focus = uiFocusDock
	m.sidebarScrollbarVisible = false
	m.textarea.Blur()
	if m.chat != nil {
		m.chat.Blur()
	}
	if d := m.btwPanel; d != nil {
		d.FocusInput()
	}
	m.invalidateFrames()
	return nil
}

// focusComposer restores keyboard focus to the main composer after leaving
// the dock while keeping the dock open.
func (m *UI) focusComposer() tea.Cmd {
	if !m.hasSession() {
		m.focus = uiFocusEditor
		return m.textarea.Focus()
	}
	if m.activeInline != nil {
		m.focusActiveInline(uiFocusEditor)
		return nil
	}
	m.focus = uiFocusEditor
	m.sidebarScrollbarVisible = false
	if m.chat != nil {
		m.chat.Blur()
	}
	return m.textarea.Focus()
}

// restoreBtwFocus returns focus to the owner that was active before the dock
// took it, defaulting to the composer.
func (m *UI) restoreBtwFocus() tea.Cmd {
	target := m.btwReturnFocus
	m.btwReturnFocus = uiFocusNone
	switch target {
	case uiFocusMain:
		m.focus = uiFocusMain
		if m.chat != nil {
			m.chat.Focus()
		}
		return nil
	default:
		return m.focusComposer()
	}
}

// toggleBtwFullscreen expands the dock into the full-screen BTW scene, or
// returns it to the dock. The scene is an escape hatch for long answers, not
// the default presentation.
func (m *UI) toggleBtwFullscreen() tea.Cmd {
	if !m.btwDockVisible() {
		return nil
	}
	m.btwFullscreen = !m.btwFullscreen
	if m.btwFullscreen {
		m.focusBtwDock()
	}
	m.updateLayoutAndSize()
	m.invalidateFrames()
	return nil
}

// closeBtwPanel persists the thread, closes either presentation and cancels
// any in-flight request. Focus returns to the previous owner for the dock and
// to the composer for the overlay, matching the overlay's old close behavior.
func (m *UI) closeBtwPanel() tea.Cmd {
	d := m.sideQuestionPanel()
	if d != nil {
		m.persistBtwThread(d.SessionID(), d)
	}
	wasDock := m.btwDock
	if m.dialog.ContainsDialog(dialog.SideQuestionID) {
		m.dialog.CloseDialog(dialog.SideQuestionID)
	}
	m.btwPanel = nil
	m.btwDock = false
	m.btwFullscreen = false
	m.updateLayoutAndSize()
	m.invalidateFrames()
	cancel := m.cancelBtwInflight()
	if m.focus != uiFocusDock {
		return cancel
	}
	var focus tea.Cmd
	if wasDock {
		focus = m.restoreBtwFocus()
	} else {
		focus = m.focusComposer()
	}
	return tea.Batch(cancel, focus)
}

// syncSideQuestionPresentation keeps one BTW state object on the right
// surface as the terminal resizes: wide terminals use the dock, narrow ones
// fall back to the overlay. The thread, draft and in-flight request move with
// the same object rather than being copied.
func (m *UI) syncSideQuestionPresentation() tea.Cmd {
	d := m.sideQuestionPanel()
	if d == nil {
		wasDock := m.btwDock || m.btwFullscreen
		m.btwDock = false
		m.btwFullscreen = false
		m.btwPanel = nil
		if wasDock {
			m.updateLayoutAndSize()
			m.invalidateFrames()
		}
		if m.focus == uiFocusDock {
			return m.focusComposer()
		}
		return nil
	}
	if m.btwPanel == nil {
		m.btwPanel = d
	}
	canDock := m.btwDockAvailable()
	if canDock && !m.btwDock {
		if m.dialog.ContainsDialog(dialog.SideQuestionID) {
			m.dialog.CloseDialog(dialog.SideQuestionID)
		}
		m.btwDock = true
		m.btwFullscreen = false
		m.updateLayoutAndSize()
		m.invalidateFrames()
		if m.dialog.HasDialogs() {
			return nil
		}
		return m.focusBtwDock()
	}
	if !canDock && m.btwDock {
		m.btwDock = false
		m.btwFullscreen = false
		if !m.dialog.ContainsDialog(dialog.SideQuestionID) {
			m.dialog.OpenDialog(d)
		} else {
			m.dialog.BringToFront(dialog.SideQuestionID)
		}
		m.updateLayoutAndSize()
		m.invalidateFrames()
		if m.focus == uiFocusDock {
			m.btwReturnFocus = uiFocusNone
			return m.focusComposer()
		}
	}
	return nil
}

// openSideQuestionPanel opens or focuses the native BTW panel, retaining the
// session's completed side thread in UI memory. A non-empty question starts a
// request immediately; an empty question just opens/focuses the input. Wide
// terminals get the non-modal right dock; compact terminals keep the overlay.
func (m *UI) openSideQuestionPanel(initialQuestion string) tea.Cmd {
	sessionID := m.currentSessionID()
	if sessionID == "" {
		return util.ReportWarn("No active session for a side question.")
	}
	if _, ok := m.sideQuestionHost(); !ok {
		return util.ReportWarn("Side questions (BTW) are not available for this session.")
	}
	d := m.sideQuestionPanel()
	if d == nil || d.SessionID() != sessionID {
		var turns []workspace.SideQuestionTurn
		if m.btwThreads != nil {
			turns = m.btwThreads[sessionID]
		}
		d = dialog.NewSideQuestion(m.com, sessionID, turns)
	} else if m.dialog.ContainsDialog(dialog.SideQuestionID) {
		m.dialog.BringToFront(dialog.SideQuestionID)
	}
	m.btwPanel = d

	if m.btwDockAvailable() {
		if m.dialog.ContainsDialog(dialog.SideQuestionID) {
			m.dialog.CloseDialog(dialog.SideQuestionID)
		}
		m.btwDock = true
		m.btwFullscreen = false
		m.updateLayoutAndSize()
		m.focusBtwDock()
	} else {
		m.btwDock = false
		m.btwFullscreen = false
		if !m.dialog.ContainsDialog(dialog.SideQuestionID) {
			m.dialog.OpenDialog(d)
		}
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
	d := m.sideQuestionPanel()
	if d == nil || d.SessionID() != msg.sessionID {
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
	if d := m.sideQuestionPanel(); d != nil {
		if d.Loading() {
			d.CancelPending()
		}
		m.persistBtwThread(d.SessionID(), d)
		m.invalidateFrames()
	}
	return m.cancelBtwInflight()
}

// insertSideAnswer inserts the latest answer into the main composer at the
// caret without sending it and preserves any draft. The dock stays open and
// hands focus to the composer, like DSH; the overlay keeps its historical
// close-on-insert behavior.
func (m *UI) insertSideAnswer(text string) tea.Cmd {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	dock := m.btwDockVisible()
	if d := m.sideQuestionPanel(); d != nil {
		m.persistBtwThread(d.SessionID(), d)
		if dock {
			if m.btwFullscreen {
				// The composer is not visible under the full-screen scene;
				// restore the dock before handing focus to it.
				m.btwFullscreen = false
				m.updateLayoutAndSize()
			}
			d.SetNotice("Inserted into the composer.")
			d.BlurInput()
		} else {
			m.dialog.CloseDialog(dialog.SideQuestionID)
			m.btwPanel = nil
		}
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
	if d := m.sideQuestionPanel(); d != nil {
		m.persistBtwThread(d.SessionID(), d)
	}
	if m.dialog != nil && m.dialog.ContainsDialog(dialog.SideQuestionID) {
		m.dialog.CloseDialog(dialog.SideQuestionID)
	}
	wasDock := m.btwDock || m.btwFullscreen
	m.btwPanel = nil
	m.btwDock = false
	m.btwFullscreen = false
	m.btwReturnFocus = uiFocusNone
	var focus tea.Cmd
	if m.focus == uiFocusDock {
		focus = m.focusComposer()
	}
	if wasDock {
		m.updateLayoutAndSize()
	}
	return tea.Batch(m.cancelBtwInflight(), focus)
}

// handleBtwDockKeys routes a key while the dock owns the keyboard. It
// implements the Esc ladder and the dock-specific close/expand keys, then
// delegates typing and the action letters to the panel. It reports false
// when the key is not the dock's business (for example when the dock is
// visible but the composer has focus).
func (m *UI) handleBtwDockKeys(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	d := m.btwPanel
	if d == nil || !m.btwDockVisible() {
		return nil, false
	}
	if m.btwFullscreen {
		switch {
		case key.Matches(msg, d.DockBlurBinding()), key.Matches(msg, d.DockFullscreenBinding()):
			return m.toggleBtwFullscreen(), true
		case key.Matches(msg, d.DockCloseBinding()):
			return m.closeBtwPanel(), true
		case key.Matches(msg, m.keyMap.Quit):
			if d.Loading() {
				return m.cancelSideQuestion(), true
			}
			return m.closeBtwPanel(), true
		case key.Matches(msg, m.keyMap.Help):
			return m.openHelpDialog(), true
		case key.Matches(msg, m.keyMap.Commands):
			return m.openCommandsDialog(), true
		case key.Matches(msg, m.keyMap.Models):
			return m.openModelsDialog(), true
		}
		return m.handleSideQuestionAction(d.HandleDockKey(msg)), true
	}
	if m.focus != uiFocusDock {
		return nil, false
	}
	switch {
	case key.Matches(msg, m.keyMap.Quit):
		// In BTW focus ctrl+c cancels an in-flight ask or closes the dock;
		// it must never raise the quit confirmation.
		if d.Loading() {
			return m.cancelSideQuestion(), true
		}
		return m.closeBtwPanel(), true
	case key.Matches(msg, m.keyMap.Tab):
		return m.focusComposer(), true
	case key.Matches(msg, d.DockBlurBinding()):
		// Esc ladder: cancel while asking, otherwise leave the input for
		// the composer without closing the dock or losing the draft.
		if d.Loading() {
			return m.cancelSideQuestion(), true
		}
		return m.focusComposer(), true
	case key.Matches(msg, d.DockCloseBinding()):
		return m.closeBtwPanel(), true
	case key.Matches(msg, d.DockFullscreenBinding()):
		return m.toggleBtwFullscreen(), true
	case key.Matches(msg, m.keyMap.Help):
		return m.openHelpDialog(), true
	case key.Matches(msg, m.keyMap.Commands):
		return m.openCommandsDialog(), true
	case key.Matches(msg, m.keyMap.Models):
		return m.openModelsDialog(), true
	}
	return m.handleSideQuestionAction(d.HandleDockKey(msg)), true
}

// btwDockStatusHelp is the compact set of dock actions shown in the status
// bar (the panel footer and searchable help carry the complete list).
func (m *UI) btwDockStatusHelp() []key.Binding {
	d := m.btwPanel
	if d == nil {
		return nil
	}
	if d.Loading() {
		binds := []key.Binding{d.DockCancelBinding(), d.DockFullscreenBinding(), d.DockCloseBinding()}
		return m.btwDockSceneLabels(binds)
	}
	binds := make([]key.Binding, 0, 4)
	if strings.TrimSpace(d.LatestAnswer()) != "" {
		binds = append(binds, d.DockInsertBinding())
	}
	binds = append(binds, d.DockFullscreenBinding(), d.DockCloseBinding())
	return m.btwDockSceneLabels(binds)
}

// btwDockSceneLabels relabels expand/cancel hints while the full-screen
// scene is open, where f2 restores the dock and Esc returns to it.
func (m *UI) btwDockSceneLabels(binds []key.Binding) []key.Binding {
	if !m.btwFullscreen {
		return binds
	}
	for i := range binds {
		keyName := binds[i].Help().Key
		if keyName == "f2" {
			binds[i].SetHelp("f2", "restore")
		}
		if keyName == "esc" {
			binds[i].SetHelp("esc", "dock")
		}
	}
	return binds
}

// handleSideQuestionAction applies one panel action for either presentation.
func (m *UI) handleSideQuestionAction(action dialog.Action) tea.Cmd {
	switch msg := action.(type) {
	case nil:
		return nil
	case dialog.ActionCmd:
		return msg.Cmd
	case dialog.ActionClose:
		return m.closeBtwPanel()
	case dialog.ActionSideQuestionAsk:
		d := m.sideQuestionPanel()
		if d == nil || msg.SessionID != m.currentSessionID() || d.SessionID() != msg.SessionID {
			return nil
		}
		if m.btwInflight != nil {
			return nil
		}
		if _, ok := m.sideQuestionHost(); !ok {
			d.SetError("Side questions (BTW) are not available right now.")
			return util.ReportWarn("Side questions (BTW) are not available right now.")
		}
		return m.startSideQuestionRequest(d, msg.SessionID, msg.Question, msg.History)
	case dialog.ActionSideQuestionCancel:
		return m.cancelSideQuestion()
	case dialog.ActionSideQuestionInsert:
		return m.insertSideAnswer(msg.Text)
	case dialog.ActionSideQuestionCopy:
		return m.copySideAnswer(msg.Text)
	case dialog.ActionSideQuestionReset:
		delete(m.btwThreads, m.currentSessionID())
		if d := m.sideQuestionPanel(); d != nil {
			d.ResetTopic()
		}
		m.invalidateFrames()
		return nil
	case dialog.ActionSideQuestionFullscreen:
		return m.toggleBtwFullscreen()
	}
	return nil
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

// drawBtwPanel paints the shared BTW state into the dock or the full-screen
// scene and records the input cursor returned by the panel.
func (m *UI) drawBtwPanel(scr uv.Screen, area uv.Rectangle, fullscreen bool) {
	d := m.btwPanel
	if d == nil {
		return
	}
	m.btwDockCursor = d.DrawDock(scr, area, fullscreen)
}
