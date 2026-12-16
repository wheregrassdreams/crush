package model

import (
	"fmt"
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

const (
	// pillHeightWithBorder is the height of a pill including its border.
	pillHeightWithBorder = 3
	// maxTaskDisplayLength is the maximum length of a task name in the pill.
	maxTaskDisplayLength = 40
	// maxQueueDisplayLength is the maximum length of a queue item in the list.
	maxQueueDisplayLength = 60
)

// pillSection represents which section of the pills panel is focused.
type pillSection int

const (
	pillSectionTodos pillSection = iota
	pillSectionQueue
)

// pillHit maps one painted pill to its section and screen rectangle.
type pillHit struct {
	section pillSection
	rect    image.Rectangle
}

// hasIncompleteTodos returns true if there are any non-completed todos.
func hasIncompleteTodos(todos []session.Todo) bool {
	return session.HasIncompleteTodos(todos)
}

// hasInProgressTodo returns true if there is at least one in-progress todo.
func hasInProgressTodo(todos []session.Todo) bool {
	for _, todo := range todos {
		if todo.Status == session.TodoStatusInProgress {
			return true
		}
	}
	return false
}

// pillFrameStyle returns the frame style of a pill. The hovered frame keeps
// the same border and padding as the resting frame so highlighting never
// changes the pill's size or moves the row.
func pillFrameStyle(t *styles.Styles, hovered []bool) lipgloss.Style {
	if len(hovered) > 0 && hovered[0] {
		return t.Pills.Hovered
	}
	return t.Pills.Focused
}

// queuePill renders the queue count pill with gradient triangles. Pills always
// render with a border; focus within the expanded panel is conveyed by the list
// shown below the pills, not by hiding a pill's border.
func queuePill(queue int, t *styles.Styles, hovered ...bool) string {
	if queue <= 0 {
		return ""
	}
	triangles := styles.ForegroundGrad(t.Pills.QueueIconBase, "▶▶▶▶▶▶▶▶▶", false, t.Pills.QueueGradFromColor, t.Pills.QueueGradToColor)
	if queue < len(triangles) {
		triangles = triangles[:queue]
	}

	text := t.Pills.QueueLabel.Render(fmt.Sprintf("%d Queued", queue))
	content := fmt.Sprintf("%s %s", strings.Join(triangles, ""), text)
	return pillFrameStyle(t, hovered).Render(content)
}

// todoPillTaskBudget returns how many columns the current task text may use
// so the pill never outgrows width. A wide panel does not grow the task
// beyond the fixed cap, and a narrow panel truncates instead of overflowing.
func todoPillTaskBudget(width int, meta string, frame lipgloss.Style) int {
	budget := maxTaskDisplayLength
	if width > 0 {
		budget = min(budget, width-frame.GetHorizontalFrameSize()-ansi.StringWidth(meta)-2)
	}
	return budget
}

// todoPill renders the todo progress pill with optional spinner and task name.
func todoPill(todos []session.Todo, spinnerView string, panelFocused bool, t *styles.Styles, width int, hovered ...bool) string {
	if !hasIncompleteTodos(todos) {
		return ""
	}

	completed := 0
	var currentTodo *session.Todo
	for i := range todos {
		switch todos[i].Status {
		case session.TodoStatusCompleted:
			completed++
		case session.TodoStatusInProgress:
			if currentTodo == nil {
				currentTodo = &todos[i]
			}
		}
	}

	total := len(todos)

	label := t.Pills.TodoLabel.Render("To-Do")
	progress := t.Pills.TodoProgress.Render(fmt.Sprintf("%d/%d", completed, total))

	var content string
	if panelFocused {
		content = fmt.Sprintf("%s %s", label, progress)
	} else if currentTodo != nil {
		taskText := currentTodo.Content
		if currentTodo.ActiveForm != "" {
			taskText = currentTodo.ActiveForm
		}
		meta := fmt.Sprintf("%s %s %s", spinnerView, label, progress)
		if badge := chat.TodoPriorityBadge(t, currentTodo.Priority); badge != "" {
			meta = fmt.Sprintf("%s %s", meta, badge)
		}
		frame := pillFrameStyle(t, hovered)
		if budget := todoPillTaskBudget(width, meta, frame); budget > 0 {
			if ansi.StringWidth(taskText) > budget {
				taskText = ansi.Truncate(taskText, budget, "…")
			}
			content = fmt.Sprintf("%s  %s", meta, t.Pills.TodoCurrentTask.Render(taskText))
		} else {
			// Even the metadata no longer fits: keep the pill inside the
			// panel rather than letting the area clip it.
			if inner := width - frame.GetHorizontalFrameSize(); inner > 0 {
				content = ansi.Truncate(meta, inner, "…")
			}
		}
	} else {
		content = fmt.Sprintf("%s %s", label, progress)
	}

	return pillFrameStyle(t, hovered).Render(content)
}

// todoList renders the expanded todo list.
func todoList(sessionTodos []session.Todo, spinnerView string, t *styles.Styles, width int) string {
	return chat.FormatTodosList(t, sessionTodos, spinnerView, width)
}

// queueList renders the expanded queue items list.
func queueList(queueItems []string, t *styles.Styles) string {
	if len(queueItems) == 0 {
		return ""
	}

	prefix := t.Pills.QueueItemPrefix.Render() + " "
	lines := make([]string, 0, len(queueItems))
	for _, item := range queueItems {
		lines = append(lines, prefix+ansi.Truncate(queueItem(item, t), maxQueueDisplayLength, "…"))
	}

	return strings.Join(lines, "\n")
}

// queueItem renders one queued prompt on a single line.
func queueItem(item string, t *styles.Styles) string {
	return t.Pills.QueueItemText.Render(singleLine(item))
}

// singleLine collapses runs of whitespace, newlines included, so a queued
// item takes exactly the one row the pills area reserves for it.
func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// pillsHeightReasonableTerminalHeight is the minimum terminal height at which
// we auto-expand pills when there are incomplete todos.
const pillsHeightReasonableTerminalHeight = 40

// autoExpandPillsIfReasonable expands the pills panel if the terminal has
// enough vertical space to show the expanded list comfortably.
func (m *UI) autoExpandPillsIfReasonable() tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	if m.activeInline != nil {
		return nil
	}
	if m.height < pillsHeightReasonableTerminalHeight {
		return nil
	}
	hasPills := hasIncompleteTodos(m.session.Todos) || m.queueCount() > 0
	if !hasPills {
		return nil
	}
	if m.pillsExpanded {
		return nil
	}
	if m.pillsAutoExpanded {
		return nil
	}
	m.pillsExpanded = true
	m.pillsAutoExpanded = true
	if hasIncompleteTodos(m.session.Todos) {
		m.focusedPillSection = pillSectionTodos
	} else {
		m.focusedPillSection = pillSectionQueue
	}
	m.updateLayoutAndSize()
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return nil
}

// togglePillsExpanded toggles the pills panel expansion state.
func (m *UI) togglePillsExpanded() tea.Cmd {
	if !m.hasSession() {
		return nil
	}
	hasPills := hasIncompleteTodos(m.session.Todos) || m.queueCount() > 0
	if !hasPills {
		return nil
	}
	m.pillsExpanded = !m.pillsExpanded
	if m.pillsExpanded {
		if hasIncompleteTodos(m.session.Todos) {
			m.focusedPillSection = pillSectionTodos
		} else {
			m.focusedPillSection = pillSectionQueue
		}
	}
	m.updateLayoutAndSize()

	// Make sure to follow scroll if follow is enabled when toggling pills.
	// Note: uses ScrollToBottom (no scrollbar) since this is layout adjustment,
	// not user-initiated scrolling.
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}

	return nil
}

// clearPillGeometry drops the painted pill targets while keeping any hover
// state that the next render may still need.
func (m *UI) clearPillGeometry() {
	m.pillsRowArea = image.Rectangle{}
	m.pillsHintArea = image.Rectangle{}
	m.pillRects = m.pillRects[:0]
	m.pillsListArea = image.Rectangle{}
	m.queueRowRects = m.queueRowRects[:0]
	m.queueActionHits = m.queueActionHits[:0]
}

// pillSectionAt maps a screen cell onto the pill painted there.
func (m *UI) pillSectionAt(x, y int) (pillSection, bool) {
	p := image.Pt(x, y)
	for _, hit := range m.pillRects {
		if p.In(hit.rect) {
			return hit.section, true
		}
	}
	return 0, false
}

// pillHintAt reports whether a screen cell is on the ctrl+t hint.
func (m *UI) pillHintAt(x, y int) bool {
	return !m.pillsHintArea.Empty() && image.Pt(x, y).In(m.pillsHintArea)
}

// setPillsHoverAt updates the pill row's pointer affordance for the pointer at
// (x, y), reporting whether it changed. pillsHoverPill is 1-based (section+1)
// so zero means no pill is hovered.
func (m *UI) setPillsHoverAt(x, y int, leave bool) bool {
	hovered := false
	hoverPill := 0
	if !leave && !m.pillsRowArea.Empty() && image.Pt(x, y).In(m.pillsRowArea) {
		hovered = true
		if section, ok := m.pillSectionAt(x, y); ok {
			hoverPill = int(section) + 1
		}
	}
	if m.pillsHovered == hovered && m.pillsHoverPill == hoverPill {
		return false
	}
	m.pillsHovered = hovered
	m.pillsHoverPill = hoverPill
	m.invalidateFrames()
	return true
}

// setPillsHover updates the pill row's pointer affordance, reporting
// whether it changed.
func (m *UI) setPillsHover(hovered bool) bool {
	changed := m.pillsHovered != hovered
	if !hovered && m.pillsHoverPill != 0 {
		m.pillsHoverPill = 0
		changed = true
	}
	if changed {
		m.pillsHovered = hovered
		m.invalidateFrames()
	}
	return changed
}

// clickPillsAt routes a press on the pill row: a pill toggles or switches its
// section through the same state as ctrl+t and the section keys, while the
// ctrl+t hint and any blank part of the row toggle the panel as before.
func (m *UI) clickPillsAt(x, y int) tea.Cmd {
	if section, ok := m.pillSectionAt(x, y); ok {
		return m.togglePillSection(section)
	}
	if m.pillHintAt(x, y) ||
		(!m.pillsRowArea.Empty() && image.Pt(x, y).In(m.pillsRowArea)) {
		return m.togglePillsExpanded()
	}
	return nil
}

// togglePillSection expands a collapsed section, collapses the open section,
// or switches the expanded panel to another section.
func (m *UI) togglePillSection(section pillSection) tea.Cmd {
	if !m.hasSession() || m.activeInline != nil {
		return nil
	}
	switch section {
	case pillSectionTodos:
		if !hasIncompleteTodos(m.session.Todos) {
			return nil
		}
	case pillSectionQueue:
		if m.queueCount() <= 0 {
			return nil
		}
	default:
		return nil
	}
	if m.pillsExpanded && m.effectiveFocusedSection() == section {
		m.pillsExpanded = false
	} else {
		m.pillsExpanded = true
		m.focusedPillSection = section
	}
	m.updateLayoutAndSize()
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return nil
}

// switchPillSection changes focus between todo and queue sections.
func (m *UI) switchPillSection(dir int) tea.Cmd {
	if !m.pillsExpanded || !m.hasSession() {
		return nil
	}
	hasIncompleteTodos := hasIncompleteTodos(m.session.Todos)
	hasQueue := m.queueCount() > 0

	if dir < 0 && m.focusedPillSection == pillSectionQueue && hasIncompleteTodos {
		m.focusedPillSection = pillSectionTodos
		m.updateLayoutAndSize()
		return nil
	}
	if dir > 0 && m.focusedPillSection == pillSectionTodos && hasQueue {
		m.focusedPillSection = pillSectionQueue
		m.updateLayoutAndSize()
		return nil
	}
	return nil
}

// effectiveFocusedSection returns the pill section that should be treated as
// focused for rendering. The stored focusedPillSection can go stale when its
// section loses all content (for example todos complete while the panel is open,
// or it defaults to todos before any todos exist). In that case we fall through
// to whichever section still has content so the expanded list stays populated.
func (m *UI) effectiveFocusedSection() pillSection {
	hasIncomplete := hasIncompleteTodos(m.session.Todos)
	hasQueue := m.queueCount() > 0
	switch m.focusedPillSection {
	case pillSectionQueue:
		if hasQueue {
			return pillSectionQueue
		}
		if hasIncomplete {
			return pillSectionTodos
		}
	default: // pillSectionTodos
		if hasIncomplete {
			return pillSectionTodos
		}
		if hasQueue {
			return pillSectionQueue
		}
	}
	return m.focusedPillSection
}

// pillsAttachmentGap reports whether the open list needs a blank row above
// the compact image strip, which otherwise sits flush against it.
func (m *UI) pillsAttachmentGap() bool {
	if !m.pillsExpanded || m.attachments == nil {
		return false
	}
	images := m.composerImagePreviewAttachments(m.textarea.Value())
	return m.attachments.ComposerHeight(m.editorContentWidth(), images) > 0
}

// hasAttachments reports whether the editor holds any attachments.
func (m *UI) hasAttachments() bool {
	return m.attachments != nil && len(m.attachments.List()) > 0
}

// changeAttachments runs change and relays out if it moved the pills gap.
func (m *UI) changeAttachments(change func() bool) bool {
	hadGap := m.pillsAttachmentGap()
	hadHeight := m.editorAttachmentsHeight()
	changed := change()
	if m.pillsAttachmentGap() != hadGap || m.editorAttachmentsHeight() != hadHeight {
		m.updateLayoutAndSize()
		m.invalidateFrames()
	}
	return changed
}

// pillsAreaHeight calculates the total height needed for the pills area.
func (m *UI) pillsAreaHeight() int {
	return m.pillsAreaHeightForWidth(m.layout.pills.Dx())
}

// pillsAreaHeightForWidth calculates the pills height for a candidate pills
// width, so layout can size the expanded queue before renderPills paints it.
func (m *UI) pillsAreaHeightForWidth(width int) int {
	if !m.hasSession() {
		return 0
	}
	// Suppress pills when an inline editor (e.g. question form) is active
	// to avoid competing for screen space.
	if m.activeInline != nil {
		return 0
	}
	hasIncomplete := hasIncompleteTodos(m.session.Todos)
	hasQueue := m.queueCount() > 0
	hasPills := hasIncomplete || hasQueue
	if !hasPills {
		return 0
	}

	pillsAreaHeight := pillHeightWithBorder
	if m.pillsExpanded {
		switch m.effectiveFocusedSection() {
		case pillSectionTodos:
			if hasIncomplete {
				pillsAreaHeight += len(m.session.Todos)
			}
		case pillSectionQueue:
			if hasQueue {
				if m.nativeQueueActive && len(m.nativeQueue) > 0 {
					contentWidth := max(width-3, 0)
					pillsAreaHeight += nativeQueueHeight(m.nativeQueue, contentWidth)
				} else {
					pillsAreaHeight += m.promptQueue.Shown()
				}
			}
		}
		if m.pillsAttachmentGap() {
			pillsAreaHeight++
		}
	}
	return pillsAreaHeight
}

// renderPills renders the pills panel, stores it in m.pillsView, and records
// the painted pill and hint rectangles used for pointer hit-testing.
func (m *UI) renderPills() {
	m.clearPillGeometry()
	m.pillsView = ""
	if !m.hasSession() {
		m.pillsHovered = false
		m.pillsHoverPill = 0
		return
	}
	// Suppress pills when an inline editor (e.g. question form) is active.
	if m.activeInline != nil {
		m.pillsHovered = false
		m.pillsHoverPill = 0
		return
	}

	width := m.layout.pills.Dx()
	if width <= 0 {
		m.pillsHovered = false
		m.pillsHoverPill = 0
		return
	}

	paddingLeft := 3
	contentWidth := max(width-paddingLeft, 0)

	hasIncomplete := hasIncompleteTodos(m.session.Todos)
	hasQueue := m.queueCount() > 0

	if !hasIncomplete && !hasQueue {
		m.pillsHovered = false
		m.pillsHoverPill = 0
		return
	}

	t := m.com.Styles
	effective := m.effectiveFocusedSection()
	todosFocused := m.pillsExpanded && effective == pillSectionTodos
	queueFocused := m.pillsExpanded && effective == pillSectionQueue

	inProgressIcon := t.Tool.TodoInProgressIcon.Render(styles.SpinnerIcon)
	if m.todoIsSpinning {
		inProgressIcon = m.todoSpinner.View()
	}

	type pillRowItem struct {
		section pillSection
		view    string
	}
	var pills []pillRowItem
	if hasIncomplete {
		hovered := m.pillsHoverPill == int(pillSectionTodos)+1
		pills = append(pills, pillRowItem{
			section: pillSectionTodos,
			view:    todoPill(m.session.Todos, inProgressIcon, m.pillsExpanded, t, contentWidth, hovered),
		})
	} else if m.pillsHoverPill == int(pillSectionTodos)+1 {
		m.pillsHoverPill = 0
	}
	if hasQueue {
		hovered := m.pillsHoverPill == int(pillSectionQueue)+1
		pills = append(pills, pillRowItem{
			section: pillSectionQueue,
			view:    queuePill(m.queueCount(), t, hovered),
		})
	} else if m.pillsHoverPill == int(pillSectionQueue)+1 {
		m.pillsHoverPill = 0
	}

	var expandedList string
	if m.pillsExpanded {
		if todosFocused && hasIncomplete {
			expandedList = todoList(m.session.Todos, inProgressIcon, t, contentWidth)
		} else if queueFocused && hasQueue {
			// Render from the memoized queue (fetched off-thread, see
			// workspace_cache.go): renderPills runs on the Update/View
			// path and must never block on a workspace round-trip.
			if m.nativeQueueActive && len(m.nativeQueue) > 0 {
				list, layouts := nativeQueueListWithHints(
					m.nativeQueue,
					m.queueSelected,
					m.queueHoverRow,
					contentWidth,
					m.focus == uiFocusEditor,
					hasIncomplete && hasQueue,
					t,
				)
				expandedList = list
				m.recordNativeQueueGeometry(layouts, paddingLeft)
			} else if items := m.promptQueue.Items(); len(items) > 0 {
				expandedList = queueList(items, t)
			}
		}
	}

	if len(pills) == 0 {
		return
	}

	pillViews := make([]string, 0, len(pills))
	totalPillWidth := 0
	for _, pill := range pills {
		pillViews = append(pillViews, pill.view)
		totalPillWidth += lipgloss.Width(pill.view)
	}
	pillsRow := lipgloss.JoinHorizontal(lipgloss.Top, pillViews...)

	helpDesc := "open"
	if m.pillsExpanded {
		helpDesc = "close"
	}
	helpKeyStyle := t.Pills.HelpKey
	helpTextStyle := t.Pills.HelpText
	if m.pillsHovered {
		// The ctrl+t hint shares the row's hover affordance while the pill
		// under the pointer gets its own frame style.
		helpKeyStyle = helpKeyStyle.Underline(true)
		helpTextStyle = helpTextStyle.Underline(true)
	}
	helpKey := helpKeyStyle.Render("ctrl+t")
	helpText := helpTextStyle.Render(helpDesc)
	helpHint := lipgloss.JoinHorizontal(lipgloss.Center, helpKey, " ", helpText)
	pillsRow = lipgloss.JoinHorizontal(lipgloss.Center, pillsRow, " ", helpHint)

	pillsArea := pillsRow
	if expandedList != "" {
		pillsArea = lipgloss.JoinVertical(lipgloss.Left, pillsRow, expandedList)
	}
	if m.pillsAttachmentGap() {
		pillsArea += "\n"
	}

	m.pillsView = t.Pills.Area.MaxWidth(width).PaddingLeft(paddingLeft).Render(pillsArea)

	// Record where the pills and the ctrl+t hint were painted so pointer
	// hits map onto the same cells the frame painted.
	originX := m.layout.pills.Min.X + paddingLeft
	originY := m.layout.pills.Min.Y
	rowHeight := min(pillHeightWithBorder, m.layout.pills.Dy())
	if rowHeight <= 0 {
		return
	}
	m.pillsRowArea = image.Rect(
		m.layout.pills.Min.X, originY,
		m.layout.pills.Max.X, originY+rowHeight,
	)
	x := originX
	for _, pill := range pills {
		w := lipgloss.Width(pill.view)
		right := min(x+w, m.layout.pills.Max.X)
		if right > x {
			m.pillRects = append(m.pillRects, pillHit{
				section: pill.section,
				rect:    image.Rect(x, originY, right, originY+rowHeight),
			})
		}
		x += w
	}
	hintX := originX + totalPillWidth + 1
	hintY := originY + (pillHeightWithBorder-1)/2
	hintRight := min(hintX+lipgloss.Width(helpHint), m.layout.pills.Max.X)
	if hintRight > hintX && hintY < originY+rowHeight {
		m.pillsHintArea = image.Rect(hintX, hintY, hintRight, hintY+1)
	}
}
