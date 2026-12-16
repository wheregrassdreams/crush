package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	// autoRecapRowHeight is the divider plus single recap line reserved above
	// the pills/composer chrome.
	autoRecapRowHeight = 2
)

// recapTimeout bounds one auxiliary recap.generate request. It is generous
// because the server runs an LLM call; the UI stays responsive meanwhile.
var recapTimeout = 2 * time.Minute

// recapCacheEntry remembers the last automatic recap attempt for one session
// and the activity key it was requested for, so reopening an unchanged
// session never sends a duplicate request.
type recapCacheEntry struct {
	key       string
	result    workspace.RecapResult
	attempted bool
}

// autoRecapState is the compact recap row shown above the composer. It is
// frontend-only chrome and never enters session messages, context or export.
type autoRecapState struct {
	sessionID string
	key       string
	result    workspace.RecapResult
	visible   bool
}

// recapGenerateMsg carries the result of an off-thread recap.generate call.
// auto distinguishes the silent on-open request from the manual panel, and gen
// discards results superseded by a session switch, dismiss or newer request.
type recapGenerateMsg struct {
	sessionID string
	key       string
	gen       uint64
	force     bool
	auto      bool
	result    workspace.RecapResult
	err       error
}

func rpcErrorDataCode(err error) string {
	var rpcErr *sideband.RPCError
	if !errors.As(err, &rpcErr) || len(rpcErr.Data) == 0 {
		return ""
	}
	var payload struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(rpcErr.Data, &payload)
	return payload.Code
}

func recapErrorText(err error) string {
	if err == nil {
		return ""
	}
	if rpcErrorDataCode(err) == "RECAP_NO_ACTIVITY" || strings.Contains(err.Error(), "RECAP_NO_ACTIVITY") {
		return "No activity to recap yet. Keep chatting, then try again."
	}
	if errors.Is(err, sideband.ErrFeatureUnavailable) || rpcErrorDataCode(err) == "FEATURE_UNAVAILABLE" ||
		strings.Contains(err.Error(), "FEATURE_UNAVAILABLE") {
		return "Recap is not available right now."
	}
	if errors.Is(err, context.Canceled) {
		return "Recap was canceled."
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sideband.ErrRequestTimeout) {
		return "Recap timed out. Try again."
	}
	return util.FormatError(err)
}

func recapOnOpenEnabled(cfg *config.Config) bool {
	if cfg == nil || cfg.Options == nil {
		return true
	}
	return cfg.Options.TUI.IsRecapOnOpenEnabled()
}

// recapActivityKey identifies the transcript state a recap was generated for.
// It includes the session, message count, last message ID/role/time so new
// activity invalidates the cache while an unchanged reopen reuses it.
func recapActivityKey(sessionID string, msgs []message.Message) string {
	if sessionID == "" || len(msgs) < 2 {
		return ""
	}
	hasUser, hasActivity := false, false
	for _, msg := range msgs {
		if msg.Role == message.User {
			hasUser = true
			continue
		}
		if len(msg.Parts) > 0 {
			hasActivity = true
		}
	}
	if !hasUser || !hasActivity {
		return ""
	}
	last := msgs[len(msgs)-1]
	id := last.ID
	if id == "" {
		id = fmt.Sprintf("index-%d", len(msgs)-1)
	}
	return fmt.Sprintf("%s|%d|%s|%s|%d", sessionID, len(msgs), id, last.Role, last.CreatedAt)
}

func (m *UI) recapHost() (workspace.RecapHost, bool) {
	if m.com == nil || m.com.Workspace == nil || !m.hasSession() {
		return nil, false
	}
	host, ok := m.com.Workspace.(workspace.RecapHost)
	if !ok || !host.RecapAvailable() {
		return nil, false
	}
	return host, true
}

func (m *UI) autoRecapActive() bool {
	return m.autoRecap.visible &&
		m.autoRecap.sessionID != "" &&
		m.currentSessionID() == m.autoRecap.sessionID &&
		strings.TrimSpace(m.autoRecap.result.Summary) != ""
}

func (m *UI) showAutoRecap(sessionID, key string, result workspace.RecapResult) {
	if sessionID == "" || sessionID != m.currentSessionID() || strings.TrimSpace(result.Summary) == "" {
		return
	}
	m.autoRecap = autoRecapState{
		sessionID: sessionID,
		key:       key,
		result:    result,
		visible:   true,
	}
	m.autoRecapHovered = false
	m.updateLayoutAndSize()
	m.invalidateFrames()
}

// maybeAutoRecap returns the on-open recap request, or nil when the config is
// opted out, the host is unavailable, there is no activity yet, or the cached
// result for the same activity key is already available / dismissed.
func (m *UI) maybeAutoRecap(sessionID string, msgs []message.Message) tea.Cmd {
	if sessionID == "" || m.com == nil || m.com.Workspace == nil {
		return nil
	}
	if !recapOnOpenEnabled(m.com.Config()) {
		return nil
	}
	key := recapActivityKey(sessionID, msgs)
	if key == "" {
		return nil
	}
	if m.recapDismissed != nil && m.recapDismissed[sessionID] == key {
		return nil
	}
	if m.recapCache != nil {
		if entry, ok := m.recapCache[sessionID]; ok && entry.key == key {
			if entry.result.Summary != "" {
				m.showAutoRecap(sessionID, key, entry.result)
			}
			return nil
		}
	}
	host, ok := m.com.Workspace.(workspace.RecapHost)
	if !ok || !host.RecapAvailable() {
		return nil
	}
	m.recapAutoGen++
	gen := m.recapAutoGen
	return m.recapGenerateCmd(m.com.Workspace, sessionID, key, false, true, gen)
}

// clearAutoRecap hides the current auto recap row and invalidates any
// in-flight automatic result. When dismissed is true the current activity key
// is remembered so the same view is not auto-recap'd again.
func (m *UI) clearAutoRecap(sessionID string, dismissed bool) {
	if sessionID != "" && m.autoRecap.sessionID != "" && m.autoRecap.sessionID != sessionID {
		return
	}
	wasActive := m.autoRecap.visible || m.autoRecap.sessionID != ""
	if dismissed && m.autoRecap.sessionID != "" && m.autoRecap.key != "" {
		if m.recapDismissed == nil {
			m.recapDismissed = make(map[string]string)
		}
		m.recapDismissed[m.autoRecap.sessionID] = m.autoRecap.key
	}
	m.autoRecap = autoRecapState{}
	m.recapAutoGen++
	m.autoRecapHovered = false
	m.recapRowArea = image.Rectangle{}
	m.recapDismissArea = image.Rectangle{}
	if wasActive {
		m.updateLayoutAndSize()
		m.invalidateFrames()
	}
}

// clearAutoRecapOnActivity hides the row when a new user message or turn
// starts. It does not mark the current activity dismissed; a later reopen with
// newer activity is a different cache key.
func (m *UI) clearAutoRecapOnActivity(sessionID string) {
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	if sessionID == "" {
		return
	}
	if m.autoRecap.sessionID == "" && sessionID != m.currentSessionID() {
		return
	}
	m.clearAutoRecap(sessionID, false)
}

// resetRecapForSessionSwitch clears the old session's auto row and manual
// dialog and invalidates any in-flight results. The per-session cache stays.
func (m *UI) resetRecapForSessionSwitch() {
	m.recapAutoGen++
	m.recapDialogGen++
	m.autoRecap = autoRecapState{}
	m.autoRecapHovered = false
	m.recapRowArea = image.Rectangle{}
	m.recapDismissArea = image.Rectangle{}
	if m.dialog != nil {
		m.dialog.CloseDialog(dialog.RecapID)
	}
}

func (m *UI) setAutoRecapHover(hovered bool) bool {
	if m.autoRecapHovered == hovered {
		return false
	}
	m.autoRecapHovered = hovered
	m.invalidateFrames()
	return true
}

func (m *UI) dismissAutoRecapFromMouse() tea.Cmd {
	m.clearAutoRecap(m.autoRecap.sessionID, true)
	return nil
}

func (m *UI) drawAutoRecap(scr uv.Screen, area image.Rectangle) {
	m.recapRowArea = image.Rectangle{}
	m.recapDismissArea = image.Rectangle{}
	if !m.autoRecapActive() || area.Dx() < 8 || area.Dy() < autoRecapRowHeight {
		m.autoRecapHovered = false
		return
	}
	t := m.com.Styles
	summary := singleLine(m.autoRecap.result.Summary)
	if summary == "" {
		m.autoRecapHovered = false
		return
	}

	dividerStyle := t.Dialog.SecondaryText
	divider := dividerStyle.Render(strings.Repeat("─", area.Dx()))
	uv.NewStyledString(divider).Draw(scr, image.Rect(area.Min.X, area.Min.Y, area.Max.X, area.Min.Y+1))

	lineStyle := t.Dialog.SecondaryText
	if m.autoRecapHovered {
		lineStyle = t.Dialog.PrimaryText
	}
	const dismissGlyph = "×"
	dismissW := ansi.StringWidth(dismissGlyph)
	lineWidth := max(0, area.Dx()-dismissW-1)
	text := "Recap: " + summary
	if ansi.StringWidth(text) > lineWidth {
		text = ansi.Truncate(text, max(0, lineWidth-1), "…")
	}
	line := lineStyle.Width(lineWidth).Render(text)
	uv.NewStyledString(line).Draw(scr, image.Rect(area.Min.X, area.Min.Y+1, area.Min.X+lineWidth, area.Min.Y+2))
	uv.NewStyledString(lineStyle.Render(dismissGlyph)).Draw(scr, image.Rect(
		area.Max.X-dismissW, area.Min.Y+1, area.Max.X, area.Min.Y+2,
	))

	m.recapRowArea = area
	m.recapDismissArea = image.Rect(
		area.Max.X-dismissW, area.Min.Y, area.Max.X, area.Max.Y,
	)
}

// recapGenerateCmd runs recap.generate off the Update goroutine with a
// bounded deadline and returns a message carrying the result.
func (m *UI) recapGenerateCmd(ws workspace.Workspace, sessionID, key string, force, auto bool, gen uint64) tea.Cmd {
	return func() tea.Msg {
		msg := recapGenerateMsg{
			sessionID: sessionID,
			key:       key,
			gen:       gen,
			force:     force,
			auto:      auto,
		}
		host, ok := ws.(workspace.RecapHost)
		if !ok || !host.RecapAvailable() {
			msg.err = fmt.Errorf("%w: recap is not available", sideband.ErrFeatureUnavailable)
			return msg
		}
		ctx, cancel := context.WithTimeout(context.Background(), recapTimeout)
		defer cancel()
		msg.result, msg.err = host.GenerateRecap(ctx, sessionID, force)
		return msg
	}
}

// openRecapDialog opens the native recap panel and starts a fresh request.
func (m *UI) openRecapDialog() tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("No active session to recap.")
	}
	if _, ok := m.recapHost(); !ok {
		return util.ReportWarn("Recap is not available for this session.")
	}
	if m.dialog.ContainsDialog(dialog.RecapID) {
		m.dialog.BringToFront(dialog.RecapID)
		return nil
	}
	d := dialog.NewRecap(m.com)
	m.dialog.OpenDialog(d)
	m.recapDialogGen++
	gen := m.recapDialogGen
	sessionID := m.currentSessionID()
	tick := d.StartLoading()
	return tea.Batch(tick, m.recapGenerateCmd(m.com.Workspace, sessionID, "", true, false, gen))
}

// openRecapPanelWithResult expands the auto recap row into the full panel
// without making another server request. Retry inside the panel requests a
// fresh recap.
func (m *UI) openRecapPanelWithResult(result workspace.RecapResult) tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	if m.dialog.ContainsDialog(dialog.RecapID) {
		m.dialog.BringToFront(dialog.RecapID)
		return nil
	}
	d := dialog.NewRecap(m.com)
	d.SetResult(result)
	m.dialog.OpenDialog(d)
	m.recapDialogGen++
	m.invalidateFrames()
	return nil
}

func (m *UI) retryRecap() tea.Cmd {
	d, ok := m.dialog.Dialog(dialog.RecapID).(*dialog.Recap)
	if !ok || d == nil {
		return m.openRecapDialog()
	}
	if !m.hasSession() {
		d.SetError("No active session to recap.")
		return nil
	}
	if _, ok := m.recapHost(); !ok {
		d.SetError("Recap is not available right now.")
		return nil
	}
	m.recapDialogGen++
	gen := m.recapDialogGen
	sessionID := m.currentSessionID()
	tick := d.StartLoading()
	return tea.Batch(tick, m.recapGenerateCmd(m.com.Workspace, sessionID, "", true, false, gen))
}

// handleRecapGenerateMsg applies an off-thread recap result to the auto row or
// the manual dialog, discarding stale results after session switches, closes
// or newer requests.
func (m *UI) handleRecapGenerateMsg(msg recapGenerateMsg) tea.Cmd {
	if msg.sessionID == "" || msg.sessionID != m.currentSessionID() {
		return nil
	}
	if msg.auto {
		if msg.gen != m.recapAutoGen {
			return nil
		}
		if m.recapCache == nil {
			m.recapCache = make(map[string]recapCacheEntry)
		}
		entry := recapCacheEntry{key: msg.key, attempted: true}
		if msg.err != nil {
			// Cache the attempt so reopening the unchanged session does not
			// hammer the server; manual recap/retry still forces a call.
			m.recapCache[msg.sessionID] = entry
			return nil
		}
		entry.result = msg.result
		m.recapCache[msg.sessionID] = entry
		if strings.TrimSpace(msg.result.Summary) == "" {
			return nil
		}
		if m.recapDismissed != nil && m.recapDismissed[msg.sessionID] == msg.key {
			return nil
		}
		m.showAutoRecap(msg.sessionID, msg.key, msg.result)
		return nil
	}

	if msg.gen != m.recapDialogGen {
		return nil
	}
	d, ok := m.dialog.Dialog(dialog.RecapID).(*dialog.Recap)
	if !ok || d == nil {
		return nil
	}
	if msg.err != nil {
		d.SetError(recapErrorText(msg.err))
	} else {
		d.SetResult(msg.result)
	}
	m.invalidateFrames()
	return nil
}

// applyRecapTitle optimistically updates the current session title and saves
// it through the existing rename path.
func (m *UI) applyRecapTitle(title string) tea.Cmd {
	title = strings.TrimSpace(title)
	if !m.hasSession() || title == "" {
		return util.ReportWarn("No active session to rename.")
	}
	m.session.Title = title
	m.invalidateFrames()
	return m.renameSession(title)
}
