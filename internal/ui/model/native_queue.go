package model

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

const (
	queueActionTimeout = 10 * time.Second
	queuePanelClear    = "clear"
)

// queueActionResultMsg reports a native queue item mutation or clear.
type queueActionResultMsg struct {
	sessionID string
	action    string
	itemID    string
	cleared   int
	items     []workspace.QueueItem
	available bool
	err       error
}

// steerPromptResultMsg reports a composer steer submission.
type steerPromptResultMsg struct {
	sessionID string
	usedQueue bool
	items     []workspace.QueueItem
	available bool
	err       error
}

type nativeQueueActionSpan struct {
	action string
	start  int
	end    int
}

type nativeQueueRowLayout struct {
	row     int
	actions []nativeQueueActionSpan
}

// queueActionHit is one painted action control in the expanded queue panel.
type queueActionHit struct {
	row    int
	action string
	rect   image.Rectangle
}

func (m *UI) queueHost() (workspace.QueueHost, bool) {
	if m.com == nil || m.com.Workspace == nil {
		return nil, false
	}
	host, ok := m.com.Workspace.(workspace.QueueHost)
	return host, ok
}

// userQueueItems returns only user-authored prompts. Internal/context
// notices stay for the model but never render or count as queue rows.
func userQueueItems(items []workspace.QueueItem) []workspace.QueueItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]workspace.QueueItem, 0, len(items))
	for _, item := range items {
		if item.UserFacing() {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// loadNativeQueue reads the native queue cache without performing IO.
func (m *UI) loadNativeQueue(sessionID string) ([]workspace.QueueItem, bool) {
	host, ok := m.queueHost()
	if !ok || sessionID == "" || !host.QueueAvailable() {
		return nil, false
	}
	return userQueueItems(host.QueueItems(sessionID)), true
}

// queueCount reports how many queued prompts the queue pill represents:
// native items when the native queue is active, else the client queue.
func (m *UI) queueCount() int {
	if m.nativeQueueActive {
		return len(m.nativeQueue)
	}
	return m.promptQueue.Shown()
}

func (m *UI) clampQueueSelection() {
	if len(m.nativeQueue) == 0 {
		m.queueSelected = 0
	} else if m.queueSelected >= len(m.nativeQueue) {
		m.queueSelected = len(m.nativeQueue) - 1
	} else if m.queueSelected < 0 {
		m.queueSelected = 0
	}
	if m.queueHoverRow < 0 || m.queueHoverRow > len(m.nativeQueue)+1 {
		m.queueHoverRow = 0
	}
}

// handleQueueUpdate refreshes the UI's memoized native queue after a
// workspace QueueUpdate event. The workspace cache is already updated, so
// this never performs an RPC.
func (m *UI) handleQueueUpdate(update workspace.QueueUpdate) []tea.Cmd {
	if m.session == nil {
		return nil
	}
	if update.SessionID != "" && update.SessionID != m.session.ID {
		return nil
	}
	prevCount := m.queueCount()
	prevActive := m.nativeQueueActive
	items, active := m.loadNativeQueue(m.session.ID)
	m.nativeQueue = items
	m.nativeQueueActive = active
	m.clampQueueSelection()
	if m.queueCount() != prevCount {
		m.updateLayoutAndSize()
	} else {
		m.renderPills()
	}
	m.invalidateFrames()
	if prevActive && !active {
		if cmd := m.dispatchPromptQueueRefresh(); cmd != nil {
			return []tea.Cmd{cmd}
		}
	}
	return nil
}

func queueItemPreview(item workspace.QueueItem) string {
	text := item.Summary.Text
	if strings.TrimSpace(text) == "" {
		var parts []string
		for _, part := range item.Content {
			if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
				parts = append(parts, part.Text)
			}
		}
		text = strings.Join(parts, " ")
	}
	text = singleLine(text)
	if text == "" && len(item.Summary.Attachments) > 0 {
		return fmt.Sprintf("[%d attachment(s)]", len(item.Summary.Attachments))
	}
	if text == "" {
		return "(empty prompt)"
	}
	return text
}

func queueItemEditText(item workspace.QueueItem) string {
	text := item.Summary.Text
	if strings.TrimSpace(text) == "" {
		var parts []string
		for _, part := range item.Content {
			if part.Type == "text" && part.Text != "" {
				parts = append(parts, part.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	return text
}

func queuePlacementLabel(placement string) string {
	switch placement {
	case workspace.QueuePlacementQueued, "":
		return workspace.QueuePlacementQueued
	case workspace.QueuePlacementSteering:
		return workspace.QueuePlacementSteering
	case workspace.QueuePlacementContext:
		return workspace.QueuePlacementContext
	default:
		return placement
	}
}

type nativeQueueActionLabel struct {
	action string
	label  string
}

func queueItemActionLabels(item workspace.QueueItem) []nativeQueueActionLabel {
	actions := make([]nativeQueueActionLabel, 0, 3)
	if item.Placement == workspace.QueuePlacementQueued || item.Placement == "" {
		actions = append(actions, nativeQueueActionLabel{action: workspace.QueueActionSteer, label: "steer"})
	}
	actions = append(actions,
		nativeQueueActionLabel{action: workspace.QueueActionEdit, label: "edit"},
		nativeQueueActionLabel{action: workspace.QueueActionRemove, label: "remove"},
	)
	return actions
}

func buildNativeQueueItemRow(item workspace.QueueItem, selected, hovered bool, width int, t *styles.Styles) (string, []nativeQueueActionSpan) {
	if width <= 0 {
		return "", nil
	}
	marker := "•"
	markerStyle := t.Pills.QueueItemPrefix
	if selected {
		marker = "›"
		markerStyle = t.Pills.QueueLabel
	} else if hovered {
		markerStyle = t.Pills.QueueLabel
	}
	placement := queuePlacementLabel(item.Placement)
	preview := queueItemPreview(item)
	plainPrefix := "  " + marker + " "
	const prefixWidth = 4
	placementWidth := ansi.StringWidth(placement)
	plain := plainPrefix + placement + " " + preview
	if width < prefixWidth+placementWidth+1+4 {
		line := ansi.Truncate(plain, width, "…")
		return t.Pills.QueueItemText.Render(line), nil
	}

	actions := queueItemActionLabels(item)
	actionsWidth := 0
	for i, action := range actions {
		if i > 0 {
			actionsWidth++
		}
		actionsWidth += ansi.StringWidth(action.label)
	}
	fixedWidth := prefixWidth + placementWidth + 1
	contentBudget := width - fixedWidth
	const minPreview = 10
	showActions := contentBudget >= minPreview+2+actionsWidth
	previewBudget := contentBudget
	if showActions {
		previewBudget = contentBudget - 2 - actionsWidth
	}
	shownPreview := ansi.Truncate(preview, max(previewBudget, 0), "…")
	placementStyle := t.Pills.QueueItemText
	if item.Placement != workspace.QueuePlacementQueued && item.Placement != "" {
		placementStyle = t.Pills.QueueLabel
	}
	var b strings.Builder
	b.WriteString(markerStyle.Render("  " + marker))
	b.WriteString(" ")
	b.WriteString(placementStyle.Render(placement))
	b.WriteString(" ")
	b.WriteString(t.Pills.QueueItemText.Render(shownPreview))
	if !showActions {
		return b.String(), nil
	}
	b.WriteString("  ")
	x := prefixWidth + placementWidth + 1 + ansi.StringWidth(shownPreview) + 2
	spans := make([]nativeQueueActionSpan, 0, len(actions))
	for i, action := range actions {
		if i > 0 {
			b.WriteString(" ")
			x++
		}
		labelWidth := ansi.StringWidth(action.label)
		spans = append(spans, nativeQueueActionSpan{
			action: action.action,
			start:  x,
			end:    x + labelWidth,
		})
		b.WriteString(t.Pills.HelpKey.Render(action.label))
		x += labelWidth
	}
	return b.String(), spans
}

func buildNativeQueueClearRow(hovered bool, width int, t *styles.Styles) (string, []nativeQueueActionSpan) {
	if width <= 0 {
		return "", nil
	}
	const prefixWidth = 2
	label := "clear all"
	budget := width - prefixWidth
	plain := "  " + label
	if budget <= 0 {
		return t.Pills.QueueItemText.Render(ansi.Truncate(plain, width, "…")), nil
	}
	if ansi.StringWidth(label) > budget {
		label = ansi.Truncate(label, budget, "…")
	}
	style := t.Pills.HelpKey
	if hovered {
		style = t.Pills.QueueLabel
	}
	row := t.Pills.QueueItemPrefix.Render("  ") + style.Render(label)
	spans := []nativeQueueActionSpan{{
		action: queuePanelClear,
		start:  prefixWidth,
		end:    prefixWidth + ansi.StringWidth(label),
	}}
	return row, spans
}

// nativeQueueList renders the expanded native queue rows and their hit
// geometry. Every row is one line; the last line is the clear-all control.
func nativeQueueList(items []workspace.QueueItem, selected, hoverRow, width int, t *styles.Styles) (string, []nativeQueueRowLayout) {
	lines := make([]string, 0, len(items)+1)
	layouts := make([]nativeQueueRowLayout, 0, len(items)+1)
	for i, item := range items {
		row, spans := buildNativeQueueItemRow(item, i == selected, hoverRow == i+1, width, t)
		lines = append(lines, row)
		layouts = append(layouts, nativeQueueRowLayout{row: i, actions: spans})
	}
	row, spans := buildNativeQueueClearRow(hoverRow == len(items)+1, width, t)
	lines = append(lines, row)
	layouts = append(layouts, nativeQueueRowLayout{row: len(items), actions: spans})
	return strings.Join(lines, "\n"), layouts
}

func (m *UI) recordNativeQueueGeometry(layouts []nativeQueueRowLayout, paddingLeft int) {
	originX := m.layout.pills.Min.X + paddingLeft
	listY := m.layout.pills.Min.Y + pillHeightWithBorder
	listArea := image.Rect(
		m.layout.pills.Min.X, listY,
		m.layout.pills.Max.X, listY+len(layouts),
	).Intersect(m.layout.pills)
	if listArea.Empty() {
		return
	}
	m.pillsListArea = listArea
	for _, row := range layouts {
		y := listY + row.row
		if y < listArea.Min.Y || y >= listArea.Max.Y {
			continue
		}
		rowRect := image.Rect(originX, y, listArea.Max.X, y+1).Intersect(listArea)
		if !rowRect.Empty() {
			m.queueRowRects = append(m.queueRowRects, rowRect)
		}
		for _, span := range row.actions {
			rect := image.Rect(originX+span.start, y, originX+span.end, y+1).Intersect(listArea)
			if rect.Empty() {
				continue
			}
			m.queueActionHits = append(m.queueActionHits, queueActionHit{
				row:    row.row,
				action: span.action,
				rect:   rect,
			})
		}
	}
}

// setQueueListHoverAt updates the hovered native queue row from pointer
// motion over the expanded list, reporting whether it changed.
func (m *UI) setQueueListHoverAt(x, y int, leave bool) bool {
	hover := 0
	if !leave && !m.pillsListArea.Empty() && image.Pt(x, y).In(m.pillsListArea) {
		for i, rect := range m.queueRowRects {
			if image.Pt(x, y).In(rect) {
				hover = i + 1
				break
			}
		}
	}
	if m.queueHoverRow == hover {
		return false
	}
	m.queueHoverRow = hover
	m.renderPills()
	m.invalidateFrames()
	return true
}

func (m *UI) clickQueueListAt(x, y int) tea.Cmd {
	p := image.Pt(x, y)
	for _, hit := range m.queueActionHits {
		if !p.In(hit.rect) {
			continue
		}
		if hit.action == queuePanelClear {
			return m.clearNativeQueueCmd()
		}
		if hit.row >= 0 && hit.row < len(m.nativeQueue) {
			return m.queueItemActionCmd(hit.row, hit.action)
		}
	}
	for i, rect := range m.queueRowRects {
		if p.In(rect) && i < len(m.nativeQueue) {
			m.queueSelected = i
			m.renderPills()
			m.invalidateFrames()
			break
		}
	}
	return nil
}

func (m *UI) queueItemActionCmd(index int, action string) tea.Cmd {
	if index < 0 || index >= len(m.nativeQueue) {
		return nil
	}
	item := m.nativeQueue[index]
	if !item.UserFacing() {
		return nil
	}
	if action == workspace.QueueActionSteer && item.Placement != workspace.QueuePlacementQueued && item.Placement != "" {
		return util.ReportInfo("Only queued prompts can be steered while a turn is running.")
	}
	return m.queueItemUpdateCmd(item.ID, action, "")
}

func (m *UI) queueItemUpdateCmd(itemID, action, content string) tea.Cmd {
	sessionID := m.currentSessionID()
	host, ok := m.queueHost()
	if !ok || !host.QueueAvailable() {
		return util.ReportWarn("The native queue is not available.")
	}
	var parts []workspace.QueueContentPart
	if action == workspace.QueueActionEdit {
		parts = workspace.QueueTextContent(content)
	}
	wasNative := m.nativeQueueActive
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queueActionTimeout)
		defer cancel()
		err := host.UpdateQueueItem(ctx, sessionID, itemID, action, parts)
		msg := queueActionResultMsg{
			sessionID: sessionID,
			action:    action,
			itemID:    itemID,
			available: wasNative && host.QueueAvailable(),
			err:       err,
		}
		if err == nil {
			msg.available = host.QueueAvailable()
			msg.items = host.QueueItems(sessionID)
		}
		return msg
	}
}

func (m *UI) openQueueEditDialog(index int) {
	if index < 0 || index >= len(m.nativeQueue) {
		return
	}
	item := m.nativeQueue[index]
	if !item.UserFacing() || m.dialog == nil {
		return
	}
	if m.dialog.ContainsDialog(dialog.QueueEditID) {
		m.dialog.BringToFront(dialog.QueueEditID)
		return
	}
	m.dialog.OpenDialog(dialog.NewQueueEdit(m.com, item.ID, queueItemEditText(item)))
}

func (m *UI) clearNativeQueueCmd() tea.Cmd {
	sessionID := m.currentSessionID()
	host, ok := m.queueHost()
	if !ok || !host.QueueAvailable() {
		return util.ReportWarn("The native queue is not available.")
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queueActionTimeout)
		defer cancel()
		cleared, err := host.ClearQueue(ctx, sessionID)
		msg := queueActionResultMsg{
			sessionID: sessionID,
			action:    queuePanelClear,
			cleared:   cleared,
			available: host.QueueAvailable(),
			err:       err,
		}
		if err == nil {
			msg.items = host.QueueItems(sessionID)
		}
		return msg
	}
}

func (m *UI) clearLegacyQueueNow() tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	cleared := m.promptQueue.Shown()
	if cleared == 0 {
		return nil
	}
	m.com.Workspace.AgentClearQueue(m.session.ID)
	m.promptQueue.ClearAll()
	m.promptQueueCheckedAt = time.Now()
	// Bump the queue generation so a fetch started before this clear
	// cannot land and repopulate the pill we just emptied.
	m.invalidatePromptQueue()
	m.updateLayoutAndSize()
	noun := "prompts"
	if cleared == 1 {
		noun = "prompt"
	}
	return util.ReportInfo(fmt.Sprintf("Cleared %d queued %s", cleared, noun))
}

func (m *UI) clearQueueActionCmd() tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	if m.nativeQueueActive {
		return m.clearNativeQueueCmd()
	}
	return m.clearLegacyQueueNow()
}

func (m *UI) applyQueueActionResult(msg queueActionResultMsg) tea.Cmd {
	if msg.err != nil {
		return util.ReportError(msg.err)
	}
	if msg.sessionID == "" || msg.sessionID == m.currentSessionID() {
		prevCount := m.queueCount()
		m.nativeQueue = userQueueItems(msg.items)
		m.nativeQueueActive = msg.available
		m.clampQueueSelection()
		if m.queueCount() != prevCount {
			m.updateLayoutAndSize()
		} else {
			m.renderPills()
		}
		m.invalidateFrames()
	}
	switch msg.action {
	case queuePanelClear:
		noun := "prompts"
		if msg.cleared == 1 {
			noun = "prompt"
		}
		return util.ReportInfo(fmt.Sprintf("Cleared %d queued %s", msg.cleared, noun))
	case workspace.QueueActionEdit:
		return util.ReportInfo("Updated queued prompt")
	case workspace.QueueActionRemove:
		return util.ReportInfo("Removed queued prompt")
	case workspace.QueueActionSteer:
		return util.ReportInfo("Steered queued prompt")
	default:
		return nil
	}
}

func (m *UI) applySteerPromptResult(msg steerPromptResultMsg) tea.Cmd {
	if msg.err != nil {
		return util.ReportError(msg.err)
	}
	if msg.usedQueue && (msg.sessionID == "" || msg.sessionID == m.currentSessionID()) {
		prevCount := m.queueCount()
		m.nativeQueue = userQueueItems(msg.items)
		m.nativeQueueActive = msg.available
		m.clampQueueSelection()
		if m.queueCount() != prevCount {
			m.updateLayoutAndSize()
		} else {
			m.renderPills()
		}
		m.invalidateFrames()
	}
	return util.ReportInfo("Steered prompt")
}

func (m *UI) handleQueuePanelKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if m.state != uiChat || !m.hasSession() || m.activeInline != nil || !m.pillsExpanded || m.focus == uiFocusEditor {
		return nil, false
	}
	if m.effectiveFocusedSection() != pillSectionQueue || !m.nativeQueueActive || len(m.nativeQueue) == 0 {
		return nil, false
	}
	switch {
	case key.Matches(msg, m.keyMap.Chat.PillUp):
		if m.queueSelected > 0 {
			m.queueSelected--
			m.renderPills()
			m.invalidateFrames()
		}
		return nil, true
	case key.Matches(msg, m.keyMap.Chat.PillDown):
		if m.queueSelected < len(m.nativeQueue)-1 {
			m.queueSelected++
			m.renderPills()
			m.invalidateFrames()
		}
		return nil, true
	case key.Matches(msg, m.keyMap.Chat.QueueSteer):
		return m.queueItemActionCmd(m.queueSelected, workspace.QueueActionSteer), true
	case key.Matches(msg, m.keyMap.Chat.QueueEdit):
		m.openQueueEditDialog(m.queueSelected)
		return nil, true
	case key.Matches(msg, m.keyMap.Chat.QueueRemove):
		return m.queueItemActionCmd(m.queueSelected, workspace.QueueActionRemove), true
	case key.Matches(msg, m.keyMap.Chat.QueueClear):
		return m.clearNativeQueueCmd(), true
	}
	return nil, false
}

// steerComposerPrompt sends the composer content with steer semantics. It
// prefers the native queue host when available, then the negotiated ACP
// steer extension, and reports an honest error when neither can steer.
func (m *UI) steerComposerPrompt() tea.Cmd {
	if m.com == nil || m.com.Workspace == nil {
		return util.ReportWarn("No workspace is connected.")
	}
	if err := m.com.Workspace.AgentReadyErr(); err != nil {
		return util.ReportError(err)
	}
	if !m.hasSession() {
		return util.ReportWarn("Steer requires an active session.")
	}
	sessionID := m.session.ID
	if !m.turnInFlight(sessionID) {
		return util.ReportWarn("No turn is in flight to steer.")
	}
	content := strings.TrimSpace(m.textarea.Value())
	var attachments []message.Attachment
	if m.attachments != nil {
		attachments = append([]message.Attachment(nil), m.attachments.List()...)
	}
	if content == "" && len(attachments) == 0 {
		return util.ReportInfo("Type a prompt to steer first.")
	}
	var cmds []tea.Cmd
	if content != "" {
		if cmd := m.recordPrompt(content); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	prevHeight := m.textarea.Height()
	if cmd := m.resetComposerDraft(prevHeight, true); cmd != nil {
		cmds = append(cmds, cmd)
	}
	ws := m.com.Workspace
	cmds = append(cmds, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queueActionTimeout)
		defer cancel()
		if host, ok := ws.(workspace.QueueHost); ok && host.QueueAvailable() {
			parts := workspace.QueueContentFromPrompt(content, attachments...)
			_, err := host.SubmitQueueItem(ctx, sessionID, parts, workspace.QueueModeSteer)
			msg := steerPromptResultMsg{
				sessionID: sessionID,
				usedQueue: true,
				available: host.QueueAvailable(),
				err:       err,
			}
			if err == nil {
				msg.items = host.QueueItems(sessionID)
			}
			return msg
		}
		if steer, ok := ws.(workspace.SteerHost); ok {
			err := steer.AgentSteer(ctx, sessionID, content, attachments...)
			return steerPromptResultMsg{sessionID: sessionID, err: err}
		}
		return steerPromptResultMsg{
			sessionID: sessionID,
			err:       errors.New("steering is not supported by the connected agent"),
		}
	})
	return tea.Batch(cmds...)
}
