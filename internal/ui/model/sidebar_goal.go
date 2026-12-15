package model

import (
	"image"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// sidebarGoalRow is the content-line span the rendered goal row occupies.
type sidebarGoalRow struct {
	line   int
	height int
}

// sidebarGoalArea is the visible screen rectangle of the goal row in the
// frame that was just drawn.
type sidebarGoalArea struct {
	rect image.Rectangle
}

// loadSessionGoal reads the cached current goal for sessionID from the
// optional GoalHost. A workspace without the host, an unavailable sideband
// goals feature, or no current goal yields nil.
func (m *UI) loadSessionGoal(sessionID string) *workspace.Goal {
	if m.com == nil || m.com.Workspace == nil || sessionID == "" {
		return nil
	}
	if !workspace.GoalHostAvailable(m.com.Workspace) {
		return nil
	}
	host := m.com.Workspace.(workspace.GoalHost)
	goal, ok := host.Goals(sessionID)
	if !ok {
		return nil
	}
	return &goal
}

// handleGoalsUpdate refreshes the sidebar goal after the workspace reports a
// cached goal change. The workspace already updated its cache, so this reads
// local state rather than issuing another RPC from Update.
func (m *UI) handleGoalsUpdate(update workspace.GoalsUpdate) {
	if m.session == nil {
		return
	}
	if update.SessionID != "" && update.SessionID != m.session.ID {
		return
	}
	m.sessionGoal = m.loadSessionGoal(m.session.ID)
}

// goalInfo renders the Goal section for tests and callers that only need the
// string.
func (m *UI) goalInfo(width int) string {
	section, _ := m.goalSection(width)
	return section
}

// goalSection renders the Goal section and reports where its row lands,
// relative to the start of the section. It returns an empty string when no
// goal is known, so the section takes no space.
func (m *UI) goalSection(width int) (string, []sidebarGoalRow) {
	if m.sessionGoal == nil {
		return "", nil
	}
	t := m.com.Styles
	title := common.Section(t, "Goal", width)
	row := goalSidebarRow(t, *m.sessionGoal, width, m.sidebarHoverGoal)
	section := lipgloss.NewStyle().Width(width).Render(title + "\n\n" + row)

	height := lipgloss.Height(lipgloss.NewStyle().Width(width).Render(row))
	if height < 1 {
		height = 1
	}
	return section, []sidebarGoalRow{{
		line:   lipgloss.Height(title) + 1, // heading and blank line
		height: height,
	}}
}

func goalSidebarRow(t *styles.Styles, goal workspace.Goal, width int, hovered bool) string {
	icon := t.Resource.WorkingIcon.Render("●")
	switch goal.Phase {
	case workspace.GoalPhasePaused:
		icon = t.Resource.BusyIcon.String()
	case workspace.GoalPhaseBlocked:
		icon = t.Resource.ErrorIcon.String()
	case workspace.GoalPhaseComplete:
		icon = t.Resource.OnlineIcon.String()
	case workspace.GoalPhaseActive:
		if goal.Activation == workspace.GoalActivationDisarmed {
			icon = t.Resource.DisabledIcon.String()
		}
	default:
		icon = t.Resource.DisabledIcon.String()
	}

	label := strings.TrimSpace(goal.Objective)
	if label == "" {
		label = "goal"
	}
	label = ansi.Truncate(label, max(0, width-2), "…")

	detail := goal.PhaseLabel()
	if rounds := goal.RoundsLabel(); rounds != "" {
		detail += " · " + rounds
	}
	detail += " · " + goal.ActivationLabel()
	row := icon + " " + t.Files.Path.Render(label) + "\n" +
		t.Resource.StatusText.Render(ansi.Truncate("  "+detail, max(width, 1), "…"))
	if blocked := goalSidebarBlockedText(goal); blocked != "" {
		row += "\n" + t.Resource.StatusText.Render(
			ansi.Truncate("  blocked: "+blocked, max(width, 1), "…"))
	}
	if !hovered {
		return row
	}
	lines := strings.Split(ansi.Strip(row), "\n")
	for i, line := range lines {
		lines[i] = t.Files.Hovered.Width(max(width, 1)).Render(line)
	}
	return strings.Join(lines, "\n")
}

func goalSidebarBlockedText(goal workspace.Goal) string {
	if goal.BlockedReason == nil {
		return ""
	}
	code := strings.TrimSpace(goal.BlockedReason.Code)
	message := strings.TrimSpace(goal.BlockedReason.Message)
	switch {
	case code != "" && message != "":
		return code + ": " + message
	case message != "":
		return message
	case code != "":
		return code
	default:
		return ""
	}
}

// sidebarGoalAt reports whether the screen cell lands on the goal row.
func (m *UI) sidebarGoalAt(x, y int) bool {
	if m.sessionGoal == nil || m.sidebarContentRect.Empty() || !image.Pt(x, y).In(m.sidebarContentRect) {
		return false
	}
	line := m.sidebarOffset + (y - m.sidebarContentRect.Min.Y)
	for _, row := range m.sidebarGoalRows {
		if line >= row.line && line < row.line+row.height {
			return true
		}
	}
	return false
}

// clickSidebarGoal opens the native Goal dialog for the current session. It
// never changes keyboard focus.
func (m *UI) clickSidebarGoal() tea.Cmd {
	if m.sessionGoal == nil {
		return nil
	}
	m.clearChatHover()
	if m.chat != nil {
		m.chat.ClearMessageFocus()
	}
	return m.openGoalDialog()
}

// setSidebarGoalHover updates the highlighted goal row, reporting whether it
// changed. Taking over the hover clears the other sidebar row highlights.
func (m *UI) setSidebarGoalHover(hovered, leave bool) bool {
	changed := false
	if m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	m.lastHover = time.Time{}
	if leave || m.sessionGoal == nil {
		hovered = false
	}
	if m.sidebarHoverFile != 0 {
		m.sidebarHoverFile = 0
		changed = true
	}
	if m.sidebarHoverSubagent != 0 {
		m.sidebarHoverSubagent = 0
		changed = true
	}
	if m.sidebarHoverJob != 0 {
		m.sidebarHoverJob = 0
		changed = true
	}
	if hovered != m.sidebarHoverGoal {
		m.sidebarHoverGoal = hovered
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
	return changed
}
