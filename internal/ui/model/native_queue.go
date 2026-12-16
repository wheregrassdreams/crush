package model

import (
	"context"
	"encoding/base64"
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

	// nativeQueueActionIndent aligns the action line under the item text.
	nativeQueueActionIndent = 4
	// nativeQueueActionGap separates action controls on one action line.
	nativeQueueActionGap = 2
)

// queueActionResultMsg reports a native queue item mutation or clear.
type queueActionResultMsg struct {
	sessionID string
	action    string
	itemID    string
	item      workspace.QueueItem
	hasItem   bool
	cleared   int
	items     []workspace.QueueItem
	available bool
	err       error
}

// steerPromptResultMsg reports a composer steer submission.
type steerPromptResultMsg struct {
	sessionID   string
	usedQueue   bool
	itemID      string
	content     string
	attachments []message.Attachment
	// draftContent and draftAttachments preserve the raw composer draft
	// (including inline tokens and pasted-text attachments) so a failed
	// steer can restore exactly what the user had typed.
	draftContent     string
	draftAttachments []message.Attachment
	tokenSnapshot    map[uint64]string
	items            []workspace.QueueItem
	available        bool
	err              error
}

type nativeQueueActionSpan struct {
	action string
	start  int
	end    int
	// line is the row-relative line the action is painted on.
	line int
}

type nativeQueueRowLayout struct {
	row     int
	height  int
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

// filterSuppressedQueueItems hides queue items already echoed into the
// transcript optimistically until the agent's queue snapshot drops them.
func (m *UI) filterSuppressedQueueItems(items []workspace.QueueItem) []workspace.QueueItem {
	items = userQueueItems(items)
	if len(items) == 0 || len(m.queueSuppressedIDs) == 0 {
		return items
	}
	out := items[:0]
	for _, item := range items {
		if m.queueSuppressedIDs[item.ID] {
			continue
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// suppressQueueItem hides one queue item ID after steering it so stale
// snapshots do not bring the row back while the prompt is being delivered.
func (m *UI) suppressQueueItem(itemID string) {
	if itemID == "" {
		return
	}
	if m.queueSuppressedIDs == nil {
		m.queueSuppressedIDs = make(map[string]bool)
	}
	m.queueSuppressedIDs[itemID] = true
}

// clearQueueSuppression resets steered-item suppression when switching
// sessions or reloading a transcript.
func (m *UI) clearQueueSuppression() {
	m.queueSuppressedIDs = nil
}

func removeQueueItemByID(items []workspace.QueueItem, itemID string) []workspace.QueueItem {
	if itemID == "" || len(items) == 0 {
		return items
	}
	out := make([]workspace.QueueItem, 0, len(items))
	for _, item := range items {
		if item.ID == itemID {
			continue
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
	m.nativeQueue = m.filterSuppressedQueueItems(items)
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
		actions = append(actions, nativeQueueActionLabel{action: workspace.QueueActionSteer, label: "s steer"})
	}
	actions = append(actions,
		nativeQueueActionLabel{action: workspace.QueueActionEdit, label: "e edit"},
		nativeQueueActionLabel{action: workspace.QueueActionRemove, label: "x remove"},
	)
	return actions
}

// nativeQueueActionIndentFor returns the action-line indent. On narrow
// widths it shrinks so the widest action hint ("x remove") still fits.
func nativeQueueActionIndentFor(width int) int {
	const widestAction = 8 // len("x remove")
	if width >= nativeQueueActionIndent+widestAction {
		return nativeQueueActionIndent
	}
	if width > widestAction {
		return width - widestAction
	}
	return 0
}

// nativeQueueActionBudget is the width available to action controls on one
// action line after the indent. It never returns zero so actions always get
// painted (truncated only on impossibly narrow widths).
func nativeQueueActionBudget(width int) int {
	budget := width - nativeQueueActionIndentFor(width)
	if budget < 1 {
		return 1
	}
	return budget
}

// wrapNativeQueueActions packs action controls into action lines. Controls
// are never dropped at narrow widths: they wrap onto another action line
// instead.
func wrapNativeQueueActions(actions []nativeQueueActionLabel, width int) [][]nativeQueueActionLabel {
	if len(actions) == 0 {
		return nil
	}
	budget := nativeQueueActionBudget(width)
	lines := make([][]nativeQueueActionLabel, 0, 1)
	line := make([]nativeQueueActionLabel, 0, len(actions))
	lineWidth := 0
	for _, action := range actions {
		w := ansi.StringWidth(action.label)
		needed := w
		if len(line) > 0 {
			needed += nativeQueueActionGap
		}
		if len(line) > 0 && lineWidth+needed > budget {
			lines = append(lines, line)
			line = make([]nativeQueueActionLabel, 0, len(actions))
			lineWidth = 0
			needed = w
		}
		line = append(line, action)
		lineWidth += needed
	}
	if len(line) > 0 {
		lines = append(lines, line)
	}
	return lines
}

// nativeQueueItemRowHeight is the number of lines one native queue item row
// occupies at width: one preview line plus the wrapped action lines.
func nativeQueueItemRowHeight(item workspace.QueueItem, width int) int {
	if width <= 0 {
		return 1
	}
	return 1 + len(wrapNativeQueueActions(queueItemActionLabels(item), width))
}

// nativeQueueHeight is the total line count of the expanded native queue
// list: item rows plus the clear/navigation footer line.
func nativeQueueHeight(items []workspace.QueueItem, width int) int {
	total := 1
	for _, item := range items {
		total += nativeQueueItemRowHeight(item, width)
	}
	return total
}

func buildNativeQueueItemRow(item workspace.QueueItem, selected, hovered bool, width int, t *styles.Styles) (string, []nativeQueueActionSpan) {
	if width <= 0 {
		return "", nil
	}
	marker := "•"
	markerStyle := t.Pills.QueueItemText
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
	placementStyle := t.Pills.QueueItemText
	if item.Placement != workspace.QueuePlacementQueued && item.Placement != "" {
		placementStyle = t.Pills.QueueLabel
	}

	lines := make([]string, 0, 2)
	previewBudget := width - prefixWidth - placementWidth - 1
	if previewBudget < 1 {
		plain := plainPrefix + placement + " " + preview
		lines = append(lines, t.Pills.QueueItemText.Render(ansi.Truncate(plain, width, "…")))
	} else {
		shownPreview := ansi.Truncate(preview, previewBudget, "…")
		var b strings.Builder
		b.WriteString(markerStyle.Render("  " + marker))
		b.WriteString(" ")
		b.WriteString(placementStyle.Render(placement))
		b.WriteString(" ")
		b.WriteString(t.Pills.QueueItemText.Render(shownPreview))
		lines = append(lines, b.String())
	}

	actions := queueItemActionLabels(item)
	wrapped := wrapNativeQueueActions(actions, width)
	actionStyle := t.Pills.HelpKey
	if selected || hovered {
		actionStyle = t.Pills.QueueLabel
	}
	indent := nativeQueueActionIndentFor(width)
	budget := nativeQueueActionBudget(width)
	spans := make([]nativeQueueActionSpan, 0, len(actions))
	lineNo := 1
	for _, lineActions := range wrapped {
		var b strings.Builder
		b.WriteString(t.Pills.QueueItemText.Render(strings.Repeat(" ", indent)))
		x := indent
		for i, action := range lineActions {
			if i > 0 {
				b.WriteString(strings.Repeat(" ", nativeQueueActionGap))
				x += nativeQueueActionGap
			}
			label := action.label
			if ansi.StringWidth(label) > budget {
				label = ansi.Truncate(label, budget, "…")
			}
			labelWidth := ansi.StringWidth(label)
			spans = append(spans, nativeQueueActionSpan{
				action: action.action,
				start:  x,
				end:    x + labelWidth,
				line:   lineNo,
			})
			b.WriteString(actionStyle.Render(label))
			x += labelWidth
		}
		lines = append(lines, b.String())
		lineNo++
	}
	return strings.Join(lines, "\n"), spans
}

// buildNativeQueueClearRow renders the footer row with clear-all and
// navigation hints for the focused queue panel.
func buildNativeQueueClearRow(hovered bool, width int, t *styles.Styles) (string, []nativeQueueActionSpan) {
	return buildNativeQueueFooterRow(hovered, width, t, false, false)
}

// buildNativeQueueFooterRow renders clear-all plus selection/navigation and
// focus-state hints. Clear-all comes first so narrow widths never drop it.
func buildNativeQueueFooterRow(hovered bool, width int, t *styles.Styles, focusEditor, hasSections bool) (string, []nativeQueueActionSpan) {
	if width <= 0 {
		return "", nil
	}
	const prefixWidth = 2
	budget := width - prefixWidth
	if budget <= 0 {
		return t.Pills.QueueItemText.Render(ansi.Truncate("  c clear all", width, "…")), nil
	}
	label := "c clear all"
	if ansi.StringWidth(label) > budget {
		label = ansi.Truncate(label, budget, "…")
	}
	style := t.Pills.HelpKey
	if hovered {
		style = t.Pills.QueueLabel
	}
	var b strings.Builder
	b.WriteString(t.Pills.QueueItemText.Render("  "))
	b.WriteString(style.Render(label))
	x := prefixWidth + ansi.StringWidth(label)
	spans := []nativeQueueActionSpan{{
		action: queuePanelClear,
		start:  prefixWidth,
		end:    x,
	}}
	hints := []string{"↑/↓ select"}
	if focusEditor {
		hints = append(hints, "tab to focus")
	} else if hasSections {
		hints = append(hints, "←/→ switch")
	}
	for _, hint := range hints {
		needed := 2 + ansi.StringWidth(hint)
		if x+needed > width {
			break
		}
		b.WriteString("  ")
		b.WriteString(t.Pills.HelpText.Render(hint))
		x += needed
	}
	return b.String(), spans
}

// nativeQueueList renders the expanded native queue rows and their hit
// geometry: one preview line plus wrapped action lines per item, then a
// clear-all/footer row.
func nativeQueueList(items []workspace.QueueItem, selected, hoverRow, width int, t *styles.Styles) (string, []nativeQueueRowLayout) {
	return nativeQueueListWithHints(items, selected, hoverRow, width, false, false, t)
}

// nativeQueueListWithHints is nativeQueueList with focus-state and section
// hints in the footer row.
func nativeQueueListWithHints(items []workspace.QueueItem, selected, hoverRow, width int, focusEditor, hasSections bool, t *styles.Styles) (string, []nativeQueueRowLayout) {
	lines := make([]string, 0, len(items)+1)
	layouts := make([]nativeQueueRowLayout, 0, len(items)+1)
	for i, item := range items {
		row, spans := buildNativeQueueItemRow(item, i == selected, hoverRow == i+1, width, t)
		height := 1
		if row != "" {
			height = strings.Count(row, "\n") + 1
		}
		lines = append(lines, row)
		layouts = append(layouts, nativeQueueRowLayout{row: i, height: height, actions: spans})
	}
	row, spans := buildNativeQueueFooterRow(hoverRow == len(items)+1, width, t, focusEditor, hasSections)
	lines = append(lines, row)
	layouts = append(layouts, nativeQueueRowLayout{row: len(items), height: 1, actions: spans})
	return strings.Join(lines, "\n"), layouts
}

func (m *UI) recordNativeQueueGeometry(layouts []nativeQueueRowLayout, paddingLeft int) {
	originX := m.layout.pills.Min.X + paddingLeft
	listY := m.layout.pills.Min.Y + pillHeightWithBorder
	totalLines := 0
	for _, row := range layouts {
		height := row.height
		if height < 1 {
			height = 1
		}
		totalLines += height
	}
	listArea := image.Rect(
		m.layout.pills.Min.X, listY,
		m.layout.pills.Max.X, listY+totalLines,
	).Intersect(m.layout.pills)
	if listArea.Empty() || totalLines == 0 {
		return
	}
	m.pillsListArea = listArea
	rowY := listY
	for _, row := range layouts {
		height := row.height
		if height < 1 {
			height = 1
		}
		rowRect := image.Rect(originX, rowY, listArea.Max.X, rowY+height).Intersect(listArea)
		if !rowRect.Empty() {
			m.queueRowRects = append(m.queueRowRects, rowRect)
		}
		for _, span := range row.actions {
			y := rowY + span.line
			if y < listArea.Min.Y || y >= listArea.Max.Y {
				continue
			}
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
		rowY += height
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
	// Clicking anywhere in the queue list hands keyboard focus to chat so
	// the advertised s/e/x/c keys work immediately instead of typing into
	// the composer.
	m.focus = uiFocusMain
	m.textarea.Blur()
	if m.chat != nil {
		m.chat.Focus()
	}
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
	if action == workspace.QueueActionEdit {
		// Editing needs the prefilled text, so it opens the edit dialog
		// instead of issuing queue.update with empty content.
		m.openQueueEditDialog(index)
		return nil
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
	var steerItem workspace.QueueItem
	hasSteerItem := false
	if action == workspace.QueueActionSteer {
		for _, candidate := range m.nativeQueue {
			if candidate.ID == itemID {
				steerItem = candidate
				hasSteerItem = true
				break
			}
		}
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
			item:      steerItem,
			hasItem:   hasSteerItem,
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

// queueItemMessageParts builds user-message content from a native queue
// item's text and any inline attachment payloads it carries.
func queueItemMessageParts(item workspace.QueueItem) []message.ContentPart {
	var texts []string
	for _, part := range item.Content {
		if (part.Type == "text" || part.Type == "") && part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if strings.TrimSpace(text) == "" {
		text = item.Summary.Text
	}
	parts := make([]message.ContentPart, 0, 1+len(item.Content))
	if text != "" {
		parts = append(parts, message.TextContent{Text: text})
	}
	for _, part := range item.Content {
		if part.Type != "image" && part.Type != "file" {
			continue
		}
		if strings.TrimSpace(part.Data) == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(part.Data)
		if err != nil || len(data) == 0 {
			continue
		}
		path := part.Name
		if path == "" {
			path = part.AttachmentID
		}
		parts = append(parts, message.BinaryContent{
			Path:     path,
			MIMEType: part.MediaType,
			Data:     data,
		})
	}
	return parts
}

// promptMessageParts builds user-message content from a composer prompt and
// its attachments.
func promptMessageParts(content string, attachments []message.Attachment) []message.ContentPart {
	parts := make([]message.ContentPart, 0, 1+len(attachments))
	if content != "" {
		parts = append(parts, message.TextContent{Text: content})
	}
	for _, at := range attachments {
		path := at.FileName
		if path == "" {
			path = at.FilePath
		}
		parts = append(parts, message.BinaryContent{
			Path:     path,
			MIMEType: at.MimeType,
			Data:     at.Content,
		})
	}
	return parts
}

// newLocalSteerMessageID returns a local-safe optimistic echo ID for steer
// paths that cannot return an agent message/item ID.
func newLocalSteerMessageID() string {
	return fmt.Sprintf("steer-local-%d", time.Now().UnixNano())
}

// echoSteeredPrompt appends an optimistic user message to the transcript so
// a steered prompt is visible immediately. The stored user/message with the
// same ID dedupes against it.
func (m *UI) echoSteeredPrompt(sessionID, itemID, content string, attachments []message.Attachment) tea.Cmd {
	if sessionID == "" || sessionID != m.currentSessionID() {
		return nil
	}
	if itemID == "" {
		itemID = newLocalSteerMessageID()
	}
	parts := promptMessageParts(content, attachments)
	if len(parts) == 0 {
		return nil
	}
	return m.appendSessionMessage(message.Message{
		ID:        itemID,
		Role:      message.User,
		SessionID: sessionID,
		Parts:     parts,
		CreatedAt: time.Now().Unix(),
	})
}

// echoSteeredQueueItem appends an optimistic user message for a queued item
// steered through queue.update.
func (m *UI) echoSteeredQueueItem(sessionID string, item workspace.QueueItem, itemID string) tea.Cmd {
	if sessionID == "" || sessionID != m.currentSessionID() {
		return nil
	}
	id := item.ID
	if id == "" {
		id = itemID
	}
	if id == "" || !item.UserFacing() {
		return nil
	}
	parts := queueItemMessageParts(item)
	if len(parts) == 0 {
		return nil
	}
	return m.appendSessionMessage(message.Message{
		ID:        id,
		Role:      message.User,
		SessionID: sessionID,
		Parts:     parts,
		CreatedAt: time.Now().Unix(),
	})
}

func (m *UI) applyQueueActionResult(msg queueActionResultMsg) tea.Cmd {
	if msg.err != nil {
		return util.ReportError(msg.err)
	}
	var cmds []tea.Cmd
	if msg.sessionID == "" || msg.sessionID == m.currentSessionID() {
		prevCount := m.queueCount()
		items := m.filterSuppressedQueueItems(msg.items)
		if msg.action == workspace.QueueActionSteer && msg.itemID != "" {
			items = removeQueueItemByID(items, msg.itemID)
			m.suppressQueueItem(msg.itemID)
		}
		m.nativeQueue = items
		m.nativeQueueActive = msg.available
		m.clampQueueSelection()
		if m.queueCount() != prevCount {
			m.updateLayoutAndSize()
		} else {
			m.renderPills()
		}
		m.invalidateFrames()
		if msg.action == workspace.QueueActionSteer && msg.hasItem {
			if cmd := m.echoSteeredQueueItem(msg.sessionID, msg.item, msg.itemID); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	switch msg.action {
	case queuePanelClear:
		noun := "prompts"
		if msg.cleared == 1 {
			noun = "prompt"
		}
		cmds = append(cmds, util.ReportInfo(fmt.Sprintf("Cleared %d queued %s", msg.cleared, noun)))
	case workspace.QueueActionEdit:
		cmds = append(cmds, util.ReportInfo("Updated queued prompt"))
	case workspace.QueueActionRemove:
		cmds = append(cmds, util.ReportInfo("Removed queued prompt"))
	case workspace.QueueActionSteer:
		cmds = append(cmds, util.ReportInfo("Steered queued prompt"))
	}
	if len(cmds) == 0 {
		return nil
	}
	if len(cmds) == 1 {
		return cmds[0]
	}
	return tea.Batch(cmds...)
}

func (m *UI) applySteerPromptResult(msg steerPromptResultMsg) tea.Cmd {
	if msg.err != nil {
		var cmds []tea.Cmd
		cmds = append(cmds, util.ReportError(msg.err))
		// Restore the draft when the failed steer left the composer empty,
		// unless the user already started typing something new.
		if (msg.sessionID == "" || msg.sessionID == m.currentSessionID()) &&
			strings.TrimSpace(m.textarea.Value()) == "" && !m.hasAttachments() {
			prevHeight := m.textarea.Height()
			restoreContent := msg.draftContent
			restoreAttachments := msg.draftAttachments
			if restoreContent == "" && len(restoreAttachments) == 0 {
				restoreContent = msg.content
				restoreAttachments = msg.attachments
			}
			if restoreContent != "" {
				m.textarea.SetValue(restoreContent)
				m.textarea.MoveToEnd()
			}
			if len(restoreAttachments) > 0 && m.attachments != nil {
				restore := append([]message.Attachment(nil), restoreAttachments...)
				m.changeAttachments(func() bool {
					for _, at := range restore {
						m.attachments.Add(at)
					}
					return true
				})
			}
			if len(restoreAttachments) > 0 || restoreContent != "" {
				m.restoreComposerTokens(msg.tokenSnapshot)
			}
			if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if len(cmds) == 1 {
			return cmds[0]
		}
		return tea.Batch(cmds...)
	}
	var cmds []tea.Cmd
	if msg.sessionID == "" || msg.sessionID == m.currentSessionID() {
		if msg.usedQueue {
			prevCount := m.queueCount()
			items := m.filterSuppressedQueueItems(msg.items)
			if msg.itemID != "" {
				items = removeQueueItemByID(items, msg.itemID)
				m.suppressQueueItem(msg.itemID)
			}
			m.nativeQueue = items
			m.nativeQueueActive = msg.available
			m.clampQueueSelection()
			if m.queueCount() != prevCount {
				m.updateLayoutAndSize()
			} else {
				m.renderPills()
			}
			m.invalidateFrames()
		}
		if cmd := m.echoSteeredPrompt(msg.sessionID, msg.itemID, msg.content, msg.attachments); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	cmds = append(cmds, util.ReportInfo("Steered prompt"))
	if len(cmds) == 1 {
		return cmds[0]
	}
	return tea.Batch(cmds...)
}

// queuePanelFocused reports whether the expanded native queue panel owns
// keyboard actions (chat/sidebar focus, not the composer).
func (m *UI) queuePanelFocused() bool {
	return m.state == uiChat && m.hasSession() && m.activeInline == nil &&
		m.pillsExpanded && m.focus != uiFocusEditor &&
		m.effectiveFocusedSection() == pillSectionQueue &&
		m.nativeQueueActive && len(m.nativeQueue) > 0
}

// nativeQueueSelectedCanSteer reports whether the selected native queue row
// is still placed as queued and therefore accepts the steer action.
func (m *UI) nativeQueueSelectedCanSteer() bool {
	if !m.nativeQueueActive || len(m.nativeQueue) == 0 {
		return false
	}
	idx := m.queueSelected
	if idx < 0 || idx >= len(m.nativeQueue) {
		return false
	}
	item := m.nativeQueue[idx]
	if !item.UserFacing() {
		return false
	}
	return item.Placement == workspace.QueuePlacementQueued || item.Placement == ""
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
	rawContent := strings.TrimSpace(m.textarea.Value())
	draftAttachments := m.orderedComposerAttachments(rawContent)
	if rawContent == "" && len(draftAttachments) == 0 {
		return util.ReportInfo("Type a prompt to steer first.")
	}
	content, attachments := m.expandComposerPastedText(rawContent, draftAttachments)
	var cmds []tea.Cmd
	if content != "" {
		if cmd := m.recordPrompt(content); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	tokenSnapshot := m.composerTokenSnapshot()
	prevHeight := m.textarea.Height()
	if cmd := m.resetComposerDraft(prevHeight, true); cmd != nil {
		cmds = append(cmds, cmd)
	}
	ws := m.com.Workspace
	ownedAttachments := append([]message.Attachment(nil), attachments...)
	cmds = append(cmds, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), queueActionTimeout)
		defer cancel()
		if host, ok := ws.(workspace.QueueHost); ok && host.QueueAvailable() {
			parts := workspace.QueueContentFromPrompt(content, ownedAttachments...)
			res, err := host.SubmitQueueItem(ctx, sessionID, parts, workspace.QueueModeSteer)
			msg := steerPromptResultMsg{
				sessionID:        sessionID,
				usedQueue:        true,
				itemID:           res.ItemID,
				content:          content,
				attachments:      ownedAttachments,
				draftContent:     rawContent,
				draftAttachments: draftAttachments,
				tokenSnapshot:    tokenSnapshot,
				available:        host.QueueAvailable(),
				err:              err,
			}
			if err == nil {
				msg.items = host.QueueItems(sessionID)
			}
			return msg
		}
		if steer, ok := ws.(workspace.SteerHost); ok {
			err := steer.AgentSteer(ctx, sessionID, content, ownedAttachments...)
			msg := steerPromptResultMsg{
				sessionID:        sessionID,
				content:          content,
				attachments:      ownedAttachments,
				draftContent:     rawContent,
				draftAttachments: draftAttachments,
				tokenSnapshot:    tokenSnapshot,
				err:              err,
			}
			if err == nil {
				msg.itemID = newLocalSteerMessageID()
			}
			return msg
		}
		return steerPromptResultMsg{
			sessionID: sessionID,
			err:       errors.New("steering is not supported by the connected agent"),
		}
	})
	return tea.Batch(cmds...)
}
