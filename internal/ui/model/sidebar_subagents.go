package model

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// subagentsInfo renders the child sessions an agent announced. It returns an
// empty string when none are known, so the section takes no space rather than
// showing an empty heading.
func (m *UI) subagentsInfo(width, maxItems int) string {
	if len(m.sessionSubagents) == 0 {
		return ""
	}
	t := m.com.Styles
	rows := make([]string, 0, len(m.sessionSubagents))
	for _, subagent := range m.sessionSubagents {
		rows = append(rows, subagentRow(t, subagent, width))
	}
	title := common.Section(t, "Agents", width)
	list := lipgloss.JoinVertical(lipgloss.Left, truncateRows(rows, maxItems, t.Files.TruncationHint)...)
	return lipgloss.NewStyle().Width(width).Render(title + "\n\n" + list)
}

// subagentRow renders one child as icon, title, state, and elapsed time. The
// elapsed clock is client-side: ACP carries no timestamps.
func subagentRow(t *styles.Styles, subagent workspace.Subagent, width int) string {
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
	if !subagent.StateSince.IsZero() {
		detail += " · " + common.FormatDuration(time.Since(subagent.StateSince))
	}

	// The title gets its own line: a narrow sidebar leaves too little of it
	// when the state and elapsed clock share the row.
	title = ansi.Truncate(title, max(0, width-2), "…")
	return icon + " " + t.Files.Path.Render(title) + "\n" +
		t.Resource.StatusText.Render(ansi.Truncate("  "+detail, width, "…"))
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
