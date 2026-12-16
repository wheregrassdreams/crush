package model

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Bounds on the two UI-owned workspace round-trips that can hang. They are
// variables so tests can shorten them.
var (
	sessionCreateTimeout = 60 * time.Second
	sessionLoadTimeout   = 60 * time.Second
)

// sessionActionKind names what to resume after an asynchronous session
// creation succeeds.
type sessionActionKind uint8

const (
	sessionActionPrompt sessionActionKind = iota
	sessionActionShell
	sessionActionOpenModels
	sessionActionOpenReasoning
)

// pendingSessionAction carries the submission that triggered a session
// creation (and, after an auth round-trip, the retry). It stays on the UI
// model across auth and failures so the work is never silently dropped.
type pendingSessionAction struct {
	kind         sessionActionKind
	prompt       string
	hidden       bool
	attachments  []message.Attachment
	fromComposer bool
	// composerDraft is the raw composer text (with inline tokens) used to
	// check whether the draft can be cleared after a deferred send.
	composerDraft string
	// sessionID is set when the action targets an existing session (a
	// mid-session auth retry) instead of creating one.
	sessionID string
}

// sessionCreatedMsg is the result of an off-thread CreateSession call.
type sessionCreatedMsg struct {
	session session.Session
	err     error
}

// sessionLoadFailedMsg reports that loading a session failed. gen guards
// against a stale load overwriting a newer session choice.
type sessionLoadFailedMsg struct {
	gen       uint64
	sessionID string
	err       error
}

// createSessionCmd runs CreateSession off the Update goroutine under a
// bounded deadline.
func (m *UI) createSessionCmd() tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sessionCreateTimeout)
		defer cancel()
		sess, err := ws.CreateSession(ctx, "")
		return sessionCreatedMsg{session: sess, err: err}
	}
}

// startSessionCreation begins an asynchronous session creation for action.
// It is a no-op with feedback while a creation is already in flight.
func (m *UI) startSessionCreation(action *pendingSessionAction) tea.Cmd {
	if m.creatingSession {
		return util.ReportInfo("Creating session, please wait…")
	}
	m.creatingSession = true
	m.sessionCreateErr = nil
	if action != nil {
		m.pendingSessionAction = action
	}
	return m.createSessionCmd()
}

// retrySessionCreation retries the session creation that last failed, or a
// pending action left waiting on authentication.
func (m *UI) retrySessionCreation() tea.Cmd {
	if m.creatingSession {
		return nil
	}
	if m.pendingSessionAction == nil && m.sessionCreateErr == nil {
		return nil
	}
	return m.startSessionCreation(m.pendingSessionAction)
}

// handleSessionCreated applies the result of CreateSession and continues
// the submission it was started for.
func (m *UI) handleSessionCreated(msg sessionCreatedMsg) []tea.Cmd {
	m.creatingSession = false
	if msg.err != nil {
		if workspace.IsAuthRequired(msg.err) && m.openAuthDialogWithNotice("Authentication required to create a session.") {
			// Keep pendingSessionAction (and the composer draft): authDoneMsg
			// retries the creation and its prompt automatically.
			return nil
		}
		m.sessionCreateErr = msg.err
		// Keep pendingSessionAction (and any draft held by the composer) so
		// pressing enter retries the same work.
		return []tea.Cmd{util.ReportError(fmt.Errorf("Could not create session: %w (press enter to retry)", msg.err))}
	}
	m.sessionCreateErr = nil
	if m.forceCompactMode {
		m.isCompact = true
	}
	action := m.pendingSessionAction
	m.pendingSessionAction = nil
	var cmds []tea.Cmd
	if msg.session.ID != "" {
		sess := msg.session
		m.session = &sess
	}
	m.setState(uiChat, m.focus)
	if msg.session.ID != "" {
		cmds = append(cmds, m.beginSessionLoad(msg.session.ID))
	}
	if action == nil {
		return cmds
	}
	switch action.kind {
	case sessionActionPrompt:
		if action.fromComposer {
			draft := action.composerDraft
			if draft == "" {
				draft = action.prompt
			}
			if cmd := m.clearComposerDraftFor(draft); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		cmds = append(cmds, m.sendMessageInternal(action.prompt, action.hidden, action.attachments...))
	case sessionActionShell:
		m.pendingBangCommand = action.prompt
	case sessionActionOpenModels:
		cmds = append(cmds, m.openModelsDialog())
	case sessionActionOpenReasoning:
		cmds = append(cmds, m.openReasoningEffortDialog())
	}
	return cmds
}

// submitComposerMessage sends a composer prompt. The composer draft and
// attachments are cleared only once a session exists and the prompt is
// handed to the agent; a failure keeps them for retry.
func (m *UI) submitComposerMessage(content string, attachments []message.Attachment, prevHeight int) tea.Cmd {
	if m.creatingSession {
		return util.ReportInfo("Creating session, please wait…")
	}
	if err := m.com.Workspace.AgentReadyErr(); err != nil {
		return util.ReportError(err)
	}
	rawDraft := content
	content, attachments = m.expandComposerPastedText(content, attachments)
	if !m.hasSession() {
		action := &pendingSessionAction{
			kind:          sessionActionPrompt,
			prompt:        content,
			attachments:   append([]message.Attachment(nil), attachments...),
			fromComposer:  true,
			composerDraft: rawDraft,
		}
		return m.startSessionCreation(action)
	}
	var cmds []tea.Cmd
	if cmd := m.resetComposerDraft(prevHeight, true); cmd != nil {
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, m.sendMessageInternal(content, false, attachments...))
	return tea.Batch(cmds...)
}

// resetComposerDraft clears the textarea and (optionally) attachments,
// returning the layout update command when the textarea height changed.
func (m *UI) resetComposerDraft(prevHeight int, clearAttachments bool) tea.Cmd {
	if m.textarea.Value() != "" || clearAttachments {
		m.textarea.Reset()
	}
	if clearAttachments {
		m.clearComposerTokens()
	}
	if clearAttachments && m.attachments != nil {
		m.changeAttachments(func() bool { m.attachments.Reset(); return true })
	}
	return m.handleTextareaHeightChange(prevHeight)
}

// clearComposerDraftFor clears the composer only when it still holds the
// prompt that was accepted for sending, so edits typed while the session was
// being created are never discarded.
func (m *UI) clearComposerDraftFor(prompt string) tea.Cmd {
	hasAttachments := m.attachments != nil && len(m.attachments.List()) > 0
	if m.textarea.Value() == "" && !hasAttachments {
		return nil
	}
	if strings.TrimSpace(m.textarea.Value()) != strings.TrimSpace(prompt) {
		return nil
	}
	prevHeight := m.textarea.Height()
	m.textarea.Reset()
	m.clearComposerTokens()
	if m.attachments != nil {
		m.changeAttachments(func() bool { m.attachments.Reset(); return true })
	}
	return m.handleTextareaHeightChange(prevHeight)
}

// beginSessionLoad marks the target session as loading and returns the
// command that fetches it. The generation lets a late result from an older
// choice be ignored instead of clobbering the newer one.
func (m *UI) beginSessionLoad(sessionID string) tea.Cmd {
	// A load for another session supersedes any pending rewind prompt.
	if m.pendingRewindSessionID != "" && m.pendingRewindSessionID != sessionID {
		m.clearPendingRewindPrompt()
	}
	m.loadGen++
	m.loadingSession = true
	m.loadingSessionID = sessionID
	m.sessionLoadErr = nil
	m.sessionLoadErrID = ""
	return m.loadSessionWithGen(sessionID, m.loadGen)
}

// beginContinueLastSession lists sessions and loads the newest off-thread,
// reporting list errors and an empty list instead of failing silently.
func (m *UI) beginContinueLastSession() tea.Cmd {
	m.loadGen++
	gen := m.loadGen
	m.loadingSession = true
	m.loadingSessionID = ""
	m.sessionLoadErr = nil
	m.sessionLoadErrID = ""
	ws := m.com.Workspace
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sessionLoadTimeout)
		defer cancel()
		sessions, err := ws.ListSessions(ctx)
		if err != nil {
			return sessionLoadFailedMsg{gen: gen, err: fmt.Errorf("list sessions: %w", err)}
		}
		if len(sessions) == 0 {
			return sessionLoadFailedMsg{gen: gen, err: errors.New("no sessions to continue")}
		}
		return m.loadSessionDataWithGen(sessions[0].ID, gen)()
	}
}

// retrySessionLoad retries the session load that last failed.
func (m *UI) retrySessionLoad() tea.Cmd {
	if m.sessionLoadErr == nil {
		return nil
	}
	if m.sessionLoadErrID != "" {
		return m.beginSessionLoad(m.sessionLoadErrID)
	}
	if m.continueLastSession && m.state == uiLanding && !m.hasSession() {
		return m.beginContinueLastSession()
	}
	return nil
}

// lifecycleNoticeLines returns the visible loading/error banner lines for
// the current session lifecycle state.
func (m *UI) lifecycleNoticeLines(width int) []string {
	if width <= 0 {
		return nil
	}
	t := m.com.Styles
	var style lipgloss.Style
	var text string
	maxLines := 5
	switch {
	case m.creatingSession:
		style = t.Status.InfoMessage
		text = "creating session…"
	case m.sessionCreateErr != nil:
		style = t.Status.ErrorMessage
		text = "Could not create session: " + util.SanitizeText(m.sessionCreateErr.Error()) + " — press enter to retry"
	case m.loadingSession:
		style = t.Status.InfoMessage
		text = "Loading session…"
	case m.sessionLoadErr != nil:
		style = t.Status.ErrorMessage
		text = "Could not load session: " + util.SanitizeText(m.sessionLoadErr.Error()) + " — press enter to retry"
	default:
		return nil
	}
	lines := wrapNoticeLines(text, width, maxLines)
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

// wrapNoticeLines sanitizes text, wraps it to width and clamps it to
// maxLines so a long error can never break the layout.
func wrapNoticeLines(text string, width, maxLines int) []string {
	if width <= 0 {
		return nil
	}
	clean := util.SanitizeText(text)
	if clean == "" {
		return nil
	}
	paragraphs := strings.Split(clean, "\n")
	var lines []string
	for _, p := range paragraphs {
		wrapped := ansi.Wordwrap(p, width, "")
		if wrapped == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, strings.Split(wrapped, "\n")...)
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[:maxLines]
		last := lines[len(lines)-1]
		if ansi.StringWidth(last)+1 <= width {
			lines[len(lines)-1] = last + "…"
		} else {
			lines[len(lines)-1] = ansi.Truncate(last, max(width-1, 0), "") + "…"
		}
	}
	return lines
}

// drawLifecycleNotice paints the loading/error banner at the bottom of the
// main area, above the editor.
func (m *UI) drawLifecycleNotice(scr uv.Screen, area uv.Rectangle) {
	lines := m.lifecycleNoticeLines(area.Dx())
	if len(lines) == 0 || area.Dy() <= 0 {
		return
	}
	if len(lines) > area.Dy() {
		lines = lines[:area.Dy()]
	}
	height := len(lines)
	rect := image.Rect(area.Min.X, area.Max.Y-height, area.Max.X, area.Max.Y)
	uv.NewStyledString(strings.Join(lines, "\n")).Draw(scr, rect)
}
