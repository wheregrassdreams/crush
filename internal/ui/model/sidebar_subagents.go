package model

import (
	"image"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// sidebarSubagentRow is the content-line span one rendered child row occupies.
type sidebarSubagentRow struct {
	index  int
	line   int
	height int
}

// sidebarSubagentArea is the visible screen rectangle of one child row in the
// frame that was just drawn. Rows scrolled partly out of the viewport are
// clipped to the visible lines.
type sidebarSubagentArea struct {
	index int
	rect  image.Rectangle
}

// subagentsInfo renders the child sessions an agent announced. It returns an
// empty string when none are known, so the section takes no space rather than
// showing an empty heading.
func (m *UI) subagentsInfo(width, maxItems int) string {
	section, _ := m.subagentsSection(width, maxItems)
	return section
}

// subagentsSection renders the Agents section and reports where each visible
// child row lands, relative to the start of the section. The spans use the
// rendered row height, so wrapped rows stay hit-testable. Rows dropped by
// maxItems are not reported.
func (m *UI) subagentsSection(width, maxItems int) (string, []sidebarSubagentRow) {
	if len(m.sessionSubagents) == 0 {
		return "", nil
	}
	t := m.com.Styles
	visible := subagentVisibleCount(len(m.sessionSubagents), maxItems)
	hovered := m.sidebarHoverSubagent - 1
	if hovered < 0 || hovered >= visible ||
		m.subagentOpenBlockReason(m.sessionSubagents[hovered]) != "" {
		hovered = -1
		m.sidebarHoverSubagent = 0
	}

	now := m.now()
	rows := make([]string, 0, len(m.sessionSubagents))
	for i, subagent := range m.sessionSubagents {
		rows = append(rows, subagentRow(t, subagent, width, i == hovered, now))
	}
	title := common.Section(t, "Agents", width)
	list := lipgloss.JoinVertical(lipgloss.Left, truncateRows(rows, maxItems, t.Files.TruncationHint)...)
	section := lipgloss.NewStyle().Width(width).Render(title + "\n\n" + list)

	spans := make([]sidebarSubagentRow, 0, visible)
	line := lipgloss.Height(title) + 1 // heading and blank line
	for i := 0; i < visible && i < len(rows); i++ {
		height := lipgloss.Height(lipgloss.NewStyle().Width(width).Render(rows[i]))
		if height < 1 {
			height = 1
		}
		spans = append(spans, sidebarSubagentRow{index: i, line: line, height: height})
		line += height
	}
	return section, spans
}

// subagentVisibleCount returns how many child rows survive truncation to
// maxItems. The last slot is spent on the "…and N more" hint.
func subagentVisibleCount(total, maxItems int) int {
	if maxItems <= 0 || total <= 0 {
		return 0
	}
	if total > maxItems {
		return maxItems - 1
	}
	return total
}

// subagentRow renders one child as icon, title, state, and elapsed time. The
// elapsed clock is client-side: ACP carries no timestamps. When hovered, the
// whole row gets the same full-width tint as a hovered modified-file row,
// with stripped text so the layout and height do not change.
func subagentRow(t *styles.Styles, subagent workspace.Subagent, width int, hovered bool, now time.Time) string {
	// The offline and needs-auth icon styles carry a preset glyph; the
	// working style has none, so each is rendered the way it expects.
	icon := t.Resource.OfflineIcon.String()
	switch subagent.State {
	case workspace.SubagentWorking:
		icon = t.Resource.WorkingIcon.Render("●")
	case workspace.SubagentNeedsAction:
		icon = t.Resource.NeedsAuthIcon.String()
	}

	title := strings.TrimSpace(subagent.Title)
	if title == "" {
		title = strings.TrimSpace(subagent.Description)
	}
	if title == "" {
		title = subagentTitleFallback(subagent.SessionID)
	}

	detail := subagentStateLabel(subagent.State)
	if elapsed := subagentElapsed(subagent, now); elapsed != "" {
		detail += " · " + elapsed
	}

	// The title gets its own line: a narrow sidebar leaves too little of it
	// when the state and elapsed clock share the row.
	title = ansi.Truncate(title, max(0, width-2), "…")
	row := icon + " " + t.Files.Path.Render(title) + "\n" +
		t.Resource.StatusText.Render(ansi.Truncate("  "+detail, width, "…"))
	if !hovered {
		return row
	}
	lines := strings.Split(ansi.Strip(row), "\n")
	for i, line := range lines {
		lines[i] = t.Files.Hovered.Width(width).Render(line)
	}
	return strings.Join(lines, "\n")
}

// subagentElapsed formats how long the child has been in its current state,
// or "" when no state change time is known.
func subagentElapsed(subagent workspace.Subagent, now time.Time) string {
	if subagent.StateSince.IsZero() {
		return ""
	}
	elapsed := now.Sub(subagent.StateSince)
	if elapsed < 0 {
		elapsed = 0
	}
	return common.FormatDuration(elapsed)
}

// subagentOpenBlockReason explains why a child row cannot be opened, or
// returns an empty string when opening it should be attempted. Capabilities
// are preflighted the same way the session picker does: unknown capabilities
// count as supported rather than blocking a choice we cannot reason about.
func (m *UI) subagentOpenBlockReason(subagent workspace.Subagent) string {
	if strings.TrimSpace(subagent.SessionID) == "" {
		return "This child session cannot be opened because it has no session ID."
	}
	if m.com == nil || m.com.Workspace == nil {
		return "This child session cannot be opened: no workspace is connected."
	}
	if m.canOpenSubagentTranscript(subagent) {
		return ""
	}
	host, ok := m.com.Workspace.(workspace.SessionResumeHost)
	if !ok {
		return ""
	}
	load, resume := host.SessionResumeCapabilities()
	if load || resume {
		return ""
	}
	return "This child session cannot be opened: sessions cannot be resumed by " + m.connectedAgentLabel() + "."
}

// canOpenSubagentTranscript reports whether the child has a sideband-backed
// transcript the workspace can read directly. Such children are excluded from
// ACP session loading, so the read-only transcript dialog is their open path.
func (m *UI) canOpenSubagentTranscript(subagent workspace.Subagent) bool {
	if !subagent.CanReadTranscript || strings.TrimSpace(subagent.SessionID) == "" {
		return false
	}
	if m.com == nil || m.com.Workspace == nil {
		return false
	}
	_, ok := m.com.Workspace.(workspace.SubagentTranscriptHost)
	return ok
}

// connectedAgentLabel names the connected agent in a blocked-row warning.
func (m *UI) connectedAgentLabel() string {
	if host, ok := m.com.Workspace.(workspace.AgentFlavorHost); ok {
		name, title, _, _, _ := host.AgentIdentity()
		if label := strings.TrimSpace(title); label != "" {
			return label
		}
		if label := strings.TrimSpace(name); label != "" {
			return label
		}
	}
	return "the connected agent"
}

// clickSidebarSubagent opens a child transcript through the asynchronous
// session load path, or warns when the row cannot be opened. It never changes
// keyboard focus, matching modified-file clicks.
func (m *UI) clickSidebarSubagent(index int) tea.Cmd {
	if index < 0 || index >= len(m.sessionSubagents) {
		return nil
	}
	m.clearChatHover()
	if m.chat != nil {
		m.chat.ClearMessageFocus()
	}
	subagent := m.sessionSubagents[index]
	if reason := m.subagentOpenBlockReason(subagent); reason != "" {
		return util.ReportWarn(reason)
	}
	if m.canOpenSubagentTranscript(subagent) {
		parentID := ""
		if m.session != nil {
			parentID = m.session.ID
		}
		m.dialog.CloseDialog(dialog.SubagentTranscriptID)
		d := dialog.NewSubagentTranscript(m.com, parentID, subagent)
		m.dialog.OpenDialog(d)
		return d.Load()
	}
	return m.beginSessionLoad(subagent.SessionID)
}

// sidebarSubagentAt maps a screen cell to the child row under it, or -1.
// The sidebar is virtually scrolled, so the visible row is offset into the
// cached content.
func (m *UI) sidebarSubagentAt(x, y int) int {
	if m.sidebarContentRect.Empty() || !image.Pt(x, y).In(m.sidebarContentRect) {
		return -1
	}
	line := m.sidebarOffset + (y - m.sidebarContentRect.Min.Y)
	for _, row := range m.sidebarSubagentRows {
		if line >= row.line && line < row.line+row.height {
			return row.index
		}
	}
	return -1
}

// subagentStateLabel names a state the way the sidebar renders it.
func subagentStateLabel(state workspace.SubagentState) string {
	switch state {
	case workspace.SubagentWorking:
		return "working"
	case workspace.SubagentIdle:
		return "idle"
	case workspace.SubagentNeedsAction:
		return "needs action"
	default:
		return "unknown"
	}
}

// subagentTitleFallback names a child the agent gave no title or description.
// A child id is opaque, so it is shortened the same way an untitled session
// is.
func subagentTitleFallback(sessionID string) string {
	if sessionID == "" {
		return "subagent"
	}
	hash := session.HashID(sessionID)
	if len(hash) > 7 {
		hash = hash[:7]
	}
	return "subagent " + hash
}
