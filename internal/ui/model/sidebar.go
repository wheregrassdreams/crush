package model

import (
	"image"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/logo"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
)

// modelInfo renders the current model information and context usage for
// the sidebar. The agent owns the model, so its label is all this side
// knows; provider and reasoning details are the agent's business.
func (m *UI) modelInfo(width int) string {
	model := m.selectedLargeModel()
	var modelName, providerName string
	if model != nil {
		modelName = model.Name
		// The agent name is the closest thing ACP has to a provider.
		providerName = model.Agent
	}

	var modelContext *common.ModelContextInfo
	if model != nil && m.session != nil {
		modelContext = &common.ModelContextInfo{
			ContextUsed:    m.session.CompletionTokens + m.session.PromptTokens,
			Cost:           m.session.Cost,
			EstimatedUsage: m.session.EstimatedUsage,
		}
	}
	return common.ModelInfo(m.com.Styles, modelName, providerName, "", modelContext, width)
}

// updateSidebarScrollState renders the sidebar content and computes scroll
// state (scrollability, max offset, clamp) before drawing. This keeps all
// state mutation in the update path rather than in the draw function.
func (m *UI) updateSidebarScrollState() {
	if m.session == nil || m.isCompact {
		return
	}

	const logoHeightBreakpoint = 30

	t := m.com.Styles
	width := m.layout.sidebar.Dx()
	height := m.layout.sidebar.Dy()

	contentWidth := max(width-2, 1)
	if m.sidebarHoverFile > len(m.sessionFiles) {
		m.sidebarHoverFile = 0
	}
	if m.sidebarHoverSubagent > len(m.sessionSubagents) {
		m.sidebarHoverSubagent = 0
	}
	if m.sidebarHoverJob > len(m.sessionJobs) {
		m.sidebarHoverJob = 0
	}
	if m.sidebarHoverGoal && m.sessionGoal == nil {
		m.sidebarHoverGoal = false
	}

	title := t.Sidebar.SessionTitle.Width(contentWidth).MaxHeight(2).Render(session.DisplayTitle(*m.session))
	cwd := common.PrettyPathWithBranch(t, m.com.Workspace.WorkingDir(), m.gitBranchLabel(), contentWidth)
	sidebarLogo := m.sidebarLogo
	if height < logoHeightBreakpoint {
		sidebarLogo = lipgloss.JoinVertical(lipgloss.Left, logo.SmallRender(m.com.Styles, contentWidth, logo.Opts{}), "")
	}

	var logoRect, contentRect image.Rectangle
	layout.Vertical(
		layout.Len(lipgloss.Height(sidebarLogo)),
		layout.Fill(1),
	).Split(m.layout.sidebar).Assign(&logoRect, &contentRect)

	contentHeight := contentRect.Dy()

	// Render all items without truncation; virtual scrolling handles overflow.
	filesSection := m.filesInfo(m.com.Workspace.WorkingDir(), contentWidth, fileChangeCount(m.sessionFiles), true, m.sidebarHoverFile-1)

	// Build the scrollable content. The subagent and job sections render
	// empty until something is announced, so they take no space in a session
	// that never uses them. They must stay before the files section: the
	// file-hover row math assumes files is last.
	sections := []string{
		title,
		"",
		cwd,
		"",
		m.modelInfo(contentWidth),
		"",
	}
	goalStart := -1
	var goalSpans []sidebarGoalRow
	if m.sessionGoal != nil {
		goalSection, spans := m.goalSection(contentWidth)
		if goalSection != "" {
			goalStart = sectionsHeight(sections)
			goalSpans = spans
			sections = append(sections, goalSection, "")
		}
	}
	agentsStart := -1
	var agentSpans []sidebarSubagentRow
	if len(m.sessionSubagents) > 0 {
		agentsSection, spans := m.subagentsSection(contentWidth, 6)
		if agentsSection != "" {
			agentsStart = sectionsHeight(sections)
			agentSpans = spans
			sections = append(sections, agentsSection, "")
		}
	}
	jobsStart := -1
	var jobSpans []sidebarJobRow
	if len(m.sessionJobs) > 0 {
		jobsSection, spans := m.jobsSection(contentWidth, sidebarJobMaxItems)
		if jobsSection != "" {
			jobsStart = sectionsHeight(sections)
			jobSpans = spans
			sections = append(sections, jobsSection, "")
		}
	}
	sections = append(sections, filesSection)
	content := lipgloss.JoinVertical(lipgloss.Left, sections...)

	// Record where each file row lands in the content so pointer motion can
	// map a visible line back to a file. The files section starts with its
	// heading and a blank line before the first row.
	m.sidebarContentRect = contentRect
	m.sidebarFileRows = m.sidebarFileRows[:0]
	if len(m.sessionFiles) > 0 {
		fileStart := 2 // heading + blank line within the files section
		for _, section := range sections[:len(sections)-1] {
			fileStart += lipgloss.Height(section)
		}
		for i := range m.sessionFiles {
			m.sidebarFileRows = append(m.sidebarFileRows, fileStart+i)
		}
	}

	// Record each rendered child row's content-line span. The spans are
	// converted to clipped screen rectangles during Draw, once the scroll
	// offset and content rect are final.
	m.sidebarGoalRows = m.sidebarGoalRows[:0]
	if goalStart >= 0 {
		for _, span := range goalSpans {
			m.sidebarGoalRows = append(m.sidebarGoalRows, sidebarGoalRow{
				line:   goalStart + span.line,
				height: span.height,
			})
		}
	}
	m.sidebarSubagentRows = m.sidebarSubagentRows[:0]
	if agentsStart >= 0 {
		for _, span := range agentSpans {
			m.sidebarSubagentRows = append(m.sidebarSubagentRows, sidebarSubagentRow{
				index:  span.index,
				line:   agentsStart + span.line,
				height: span.height,
			})
		}
	}
	m.sidebarJobRows = m.sidebarJobRows[:0]
	if jobsStart >= 0 {
		for _, span := range jobSpans {
			m.sidebarJobRows = append(m.sidebarJobRows, sidebarJobRow{
				index:  span.index,
				line:   jobsStart + span.line,
				height: span.height,
			})
		}
	}

	totalLines := strings.Count(content, "\n") + 1
	m.sidebarContent = content
	m.sidebarTotalLines = totalLines
	m.sidebarContentWidth = contentWidth
	m.sidebarContentHeight = contentHeight
	m.sidebarDrawLogo = sidebarLogo
	m.sidebarScrollable = totalLines > contentHeight
	m.sidebarMaxOffsetVal = max(0, totalLines-contentHeight)

	// If the sidebar is focused but no longer scrollable (e.g. after a
	// resize), return focus to the chat.
	if m.focus == uiFocusSidebar && !m.sidebarScrollable {
		m.focus = uiFocusMain
		m.chat.Focus()
	}

	// Clamp sidebarOffset.
	if m.sidebarOffset > m.sidebarMaxOffsetVal {
		m.sidebarOffset = m.sidebarMaxOffsetVal
	}
}

// drawSidebar renders the chat sidebar with a fixed logo and a
// virtual-scrolling content area with an auto-hiding scrollbar. While the
// sidebar is focused, the scrollbar stays visible.
func (m *UI) drawSidebar(scr uv.Screen, area uv.Rectangle) {
	m.sidebarGoalAreas = m.sidebarGoalAreas[:0]
	m.sidebarSubagentAreas = m.sidebarSubagentAreas[:0]
	m.sidebarJobAreas = m.sidebarJobAreas[:0]
	if m.session == nil {
		return
	}

	sidebarLogo := m.sidebarDrawLogo
	contentWidth := m.sidebarContentWidth
	contentHeight := m.sidebarContentHeight
	totalLines := m.sidebarTotalLines

	var logoRect, contentRect image.Rectangle
	layout.Vertical(
		layout.Len(lipgloss.Height(sidebarLogo)),
		layout.Fill(1),
	).Split(area).Assign(&logoRect, &contentRect)

	// Slice visible lines.
	end := min(m.sidebarOffset+contentHeight, totalLines)
	lines := strings.Split(m.sidebarContent, "\n")
	visibleLines := lines[m.sidebarOffset:end]
	visibleStr := strings.Join(visibleLines, "\n")

	// Record the visible screen rectangle of each child row after the
	// scroll offset is applied. Partially visible rows are clipped to the
	// painted content region; rows fully above or below it are skipped.
	visibleTop := m.sidebarOffset
	visibleBottom := end
	for _, row := range m.sidebarGoalRows {
		top := max(row.line, visibleTop)
		bottom := min(row.line+row.height, visibleBottom)
		if top >= bottom {
			continue
		}
		y0 := contentRect.Min.Y + (top - visibleTop)
		y1 := contentRect.Min.Y + (bottom - visibleTop)
		m.sidebarGoalAreas = append(m.sidebarGoalAreas, sidebarGoalArea{
			rect: image.Rect(contentRect.Min.X, y0, contentRect.Max.X, y1),
		})
	}
	for _, row := range m.sidebarSubagentRows {
		top := max(row.line, visibleTop)
		bottom := min(row.line+row.height, visibleBottom)
		if top >= bottom {
			continue
		}
		y0 := contentRect.Min.Y + (top - visibleTop)
		y1 := contentRect.Min.Y + (bottom - visibleTop)
		m.sidebarSubagentAreas = append(m.sidebarSubagentAreas, sidebarSubagentArea{
			index: row.index,
			rect:  image.Rect(contentRect.Min.X, y0, contentRect.Max.X, y1),
		})
	}
	for _, row := range m.sidebarJobRows {
		top := max(row.line, visibleTop)
		bottom := min(row.line+row.height, visibleBottom)
		if top >= bottom {
			continue
		}
		y0 := contentRect.Min.Y + (top - visibleTop)
		y1 := contentRect.Min.Y + (bottom - visibleTop)
		m.sidebarJobAreas = append(m.sidebarJobAreas, sidebarJobArea{
			index: row.index,
			rect:  image.Rect(contentRect.Min.X, y0, contentRect.Max.X, y1),
		})
	}

	// Determine scrollbar visibility: always visible when focused, otherwise
	// auto-hide.
	scrollbarVisible := totalLines > contentHeight && (m.sidebarScrollbarVisible || m.focus == uiFocusSidebar)

	// Draw the fixed logo.
	uv.NewStyledString(
		lipgloss.NewStyle().
			MaxWidth(contentWidth).
			MaxHeight(lipgloss.Height(sidebarLogo)).
			Render(sidebarLogo),
	).Draw(scr, logoRect)

	// Draw the visible content in the scrollable area.
	uv.NewStyledString(
		lipgloss.NewStyle().
			MaxWidth(contentWidth).
			MaxHeight(contentHeight).
			Render(visibleStr),
	).Draw(scr, contentRect)

	// Draw scrollbar in the reserved column.
	m.sidebarScrollbarArea = image.Rectangle{}
	if scrollbarVisible {
		geo := common.NewScrollbarGeometry(contentHeight, totalLines, contentHeight, m.sidebarOffset)
		if geo.Visible() {
			m.sidebarScrollbarGeo = geo
			m.sidebarScrollbarArea = geo.Rect(image.Pt(area.Max.X-1, contentRect.Min.Y))
			scrollbar := common.ScrollbarGeometryRows(
				m.com.Styles,
				geo,
				common.ScrollbarStateFor(m.sidebarScrollbarHovered, m.sidebarScrollbarDragging),
			)
			uv.NewStyledString(scrollbar).Draw(scr, m.sidebarScrollbarArea)
		}
	}
	if m.sidebarScrollbarArea.Empty() {
		m.sidebarScrollbarHovered = false
		m.sidebarScrollbarDragging = false
		m.sidebarScrollbarGrab = 0
	}
}

// sectionsHeight returns the number of lines the given sections occupy when
// stacked vertically.
func sectionsHeight(sections []string) int {
	height := 0
	for _, section := range sections {
		height += lipgloss.Height(section)
	}
	return height
}

// fileChangeCount returns the number of files the session modified. An entry
// without diff statistics still counts: the agent reported a real path.
func fileChangeCount(files []SessionFile) int {
	return len(files)
}

// SetSidebarScrollbarHover updates the sidebar scrollbar's pointer-hover
// affordance and reports whether the painted bar changed.
func (m *UI) SetSidebarScrollbarHover(hovered bool) bool {
	if m.sidebarScrollbarHovered == hovered {
		return false
	}
	m.sidebarScrollbarHovered = hovered
	return true
}

// SidebarScrollbarPress handles a press at row y (0 is the top of the
// painted bar). The thumb starts a drag; the track pages toward the pointer.
func (m *UI) SidebarScrollbarPress(y int) {
	if !m.sidebarScrollbarGeo.Visible() {
		return
	}
	switch m.sidebarScrollbarGeo.HitTest(0, y) {
	case common.ScrollbarHitThumb:
		m.sidebarScrollbarDragging = true
		m.sidebarScrollbarGrab = y - m.sidebarScrollbarGeo.ThumbTop
	case common.ScrollbarHitTrack:
		m.sidebarScrollbarDragging = false
		if direction := m.sidebarScrollbarGeo.PageDirection(y); direction != 0 {
			m.setSidebarScrollOffset(m.sidebarOffset + direction*max(1, m.sidebarScrollbarGeo.ViewportSize))
		}
	default:
		m.sidebarScrollbarDragging = false
	}
}

// SidebarScrollbarDrag moves the captured thumb to row y, scrolling the
// sidebar by the difference from its current offset.
func (m *UI) SidebarScrollbarDrag(y int) {
	if !m.sidebarScrollbarDragging || !m.sidebarScrollbarGeo.Visible() {
		return
	}
	target := m.sidebarScrollbarGeo.OffsetForThumbTop(y - m.sidebarScrollbarGrab)
	m.setSidebarScrollOffset(target)
}

// SidebarScrollbarRelease ends a sidebar scrollbar drag.
func (m *UI) SidebarScrollbarRelease() {
	m.sidebarScrollbarDragging = false
	m.sidebarScrollbarGrab = 0
}

// setSidebarScrollOffset clamps offset and reveals the sidebar scrollbar,
// restarting its auto-hide deadline. It reports whether the offset changed.
func (m *UI) setSidebarScrollOffset(offset int) bool {
	offset = max(0, min(offset, m.sidebarMaxOffsetVal))
	changed := offset != m.sidebarOffset
	m.sidebarOffset = offset
	// Any interaction reveals the bar and restarts its deadline, even when
	// the offset is already clamped at a boundary.
	m.sidebarScrollbarSeq++
	m.sidebarScrollbarVisible = true
	return changed
}
