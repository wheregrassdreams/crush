package model

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

const (
	sidebarJobMaxItems     = 6
	sidebarJobFetchTimeout = 10 * time.Second
)

// sidebarJobRow is the content-line span one rendered job row occupies.
type sidebarJobRow struct {
	index  int
	line   int
	height int
}

// sidebarJobArea is the visible screen rectangle of one job row in the frame
// that was just drawn.
type sidebarJobArea struct {
	index int
	rect  image.Rectangle
}

// jobsRefreshedMsg delivers the result of an off-thread jobs.list refresh.
type jobsRefreshedMsg struct {
	sessionID string
	jobs      []workspace.BackgroundJob
	err       error
}

// loadSessionJobs reads the cached background jobs for sessionID from the
// optional JobHost. A workspace without the host has no jobs.
func (m *UI) loadSessionJobs(sessionID string) []workspace.BackgroundJob {
	if m.com == nil || m.com.Workspace == nil {
		return nil
	}
	host, ok := m.com.Workspace.(workspace.JobHost)
	if !ok {
		return nil
	}
	return host.Jobs(sessionID)
}

// refreshSessionJobs fetches jobs.list for sessionID off the Update loop and
// returns the resulting cache snapshot.
func (m *UI) refreshSessionJobs(sessionID string) tea.Cmd {
	if m.com == nil || m.com.Workspace == nil || sessionID == "" {
		return nil
	}
	host, ok := m.com.Workspace.(workspace.JobHost)
	if !ok {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sidebarJobFetchTimeout)
		defer cancel()
		err := host.RefreshJobs(ctx, sessionID)
		return jobsRefreshedMsg{
			sessionID: sessionID,
			jobs:      host.Jobs(sessionID),
			err:       err,
		}
	}
}

func (m *UI) applyJobsRefreshed(msg jobsRefreshedMsg) {
	if m.session == nil || msg.sessionID != m.session.ID {
		return
	}
	m.sessionJobs = msg.jobs
	if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
		slog.Debug("Failed to refresh background jobs", "session_id", msg.sessionID, "error", msg.err)
	}
}

// handleJobsUpdate refreshes the sidebar rows after the workspace reports a
// jobs cache change. The workspace already updated its cache, so this reads
// local state rather than issuing another RPC from Update.
func (m *UI) handleJobsUpdate(update workspace.JobsUpdate) {
	if m.session == nil {
		return
	}
	if update.SessionID != "" && update.SessionID != m.session.ID {
		return
	}
	if m.com == nil || m.com.Workspace == nil {
		m.sessionJobs = nil
		return
	}
	host, ok := m.com.Workspace.(workspace.JobHost)
	if !ok {
		m.sessionJobs = nil
		return
	}
	m.sessionJobs = host.Jobs(m.session.ID)
}

// jobsInfo renders the Jobs section for tests and callers that only need the
// string.
func (m *UI) jobsInfo(width, maxItems int) string {
	section, _ := m.jobsSection(width, maxItems)
	return section
}

// jobsSection renders the Jobs section and reports where each visible row
// lands, relative to the start of the section. It returns an empty string
// when no jobs are known, so the section takes no space.
func (m *UI) jobsSection(width, maxItems int) (string, []sidebarJobRow) {
	if len(m.sessionJobs) == 0 {
		return "", nil
	}
	t := m.com.Styles
	visible := subagentVisibleCount(len(m.sessionJobs), maxItems)
	hovered := m.sidebarHoverJob - 1
	if hovered < 0 || hovered >= visible {
		hovered = -1
		m.sidebarHoverJob = 0
	}

	now := time.Now()
	rows := make([]string, 0, len(m.sessionJobs))
	for i, job := range m.sessionJobs {
		rows = append(rows, jobSidebarRow(t, job, width, i == hovered, now))
	}
	titleText := fmt.Sprintf("Jobs (%d)", len(m.sessionJobs))
	if maxWidth := max(width, 1); lipgloss.Width(titleText) > maxWidth {
		titleText = ansi.Truncate(titleText, maxWidth, "…")
	}
	title := common.Section(t, titleText, width)
	list := lipgloss.JoinVertical(lipgloss.Left, truncateRows(rows, maxItems, t.Files.TruncationHint)...)
	section := lipgloss.NewStyle().Width(width).Render(title + "\n\n" + list)

	spans := make([]sidebarJobRow, 0, visible)
	line := lipgloss.Height(title) + 1 // heading and blank line
	for i := 0; i < visible && i < len(rows); i++ {
		height := lipgloss.Height(lipgloss.NewStyle().Width(width).Render(rows[i]))
		if height < 1 {
			height = 1
		}
		spans = append(spans, sidebarJobRow{index: i, line: line, height: height})
		line += height
	}
	return section, spans
}

func jobSidebarRow(t *styles.Styles, job workspace.BackgroundJob, width int, hovered bool, now time.Time) string {
	icon := t.Resource.DisabledIcon.String()
	switch job.Status {
	case workspace.JobStatusRunning:
		icon = t.Resource.WorkingIcon.Render("●")
	case workspace.JobStatusStopping:
		icon = t.Resource.BusyIcon.String()
	case workspace.JobStatusCompleted:
		icon = t.Resource.OnlineIcon.String()
	case workspace.JobStatusFailed:
		icon = t.Resource.ErrorIcon.String()
	case workspace.JobStatusKilled:
		icon = t.Resource.OfflineIcon.String()
	}

	label := strings.TrimSpace(job.Label)
	if label == "" {
		label = strings.TrimSpace(job.Kind)
	}
	if label == "" {
		label = strings.TrimSpace(job.JobID)
	}
	if label == "" {
		label = "job"
	}
	label = ansi.Truncate(label, max(0, width-2), "…")

	detail := jobStateLabel(job.Status)
	if job.Progress != "" {
		detail += " · " + job.Progress
	}
	if elapsed := jobStateElapsed(job, now); elapsed != "" {
		detail += " · " + elapsed
	}
	row := icon + " " + t.Files.Path.Render(label) + "\n" +
		t.Resource.StatusText.Render(ansi.Truncate("  "+detail, max(width, 1), "…"))
	if !hovered {
		return row
	}
	lines := strings.Split(ansi.Strip(row), "\n")
	for i, line := range lines {
		lines[i] = t.Files.Hovered.Width(width).Render(line)
	}
	return strings.Join(lines, "\n")
}

func jobStateLabel(status workspace.JobStatus) string {
	switch status {
	case workspace.JobStatusRunning:
		return "running"
	case workspace.JobStatusStopping:
		return "stopping"
	case workspace.JobStatusCompleted:
		return "completed"
	case workspace.JobStatusFailed:
		return "failed"
	case workspace.JobStatusKilled:
		return "killed"
	default:
		return "unknown"
	}
}

func jobStateElapsed(job workspace.BackgroundJob, now time.Time) string {
	if job.StartedAt.IsZero() {
		return ""
	}
	end := job.FinishedAt
	if end.IsZero() {
		end = now
	}
	if end.Before(job.StartedAt) {
		return common.FormatDuration(0)
	}
	return common.FormatDuration(end.Sub(job.StartedAt))
}

// sidebarJobAt maps a screen cell to the job row under it, or -1.
func (m *UI) sidebarJobAt(x, y int) int {
	if m.sidebarContentRect.Empty() || !image.Pt(x, y).In(m.sidebarContentRect) {
		return -1
	}
	line := m.sidebarOffset + (y - m.sidebarContentRect.Min.Y)
	for _, row := range m.sidebarJobRows {
		if line >= row.line && line < row.line+row.height {
			return row.index
		}
	}
	return -1
}

// clickSidebarJob opens the output overlay for one background job and starts
// loading its output. It never changes keyboard focus.
func (m *UI) clickSidebarJob(index int) tea.Cmd {
	if index < 0 || index >= len(m.sessionJobs) {
		return nil
	}
	m.clearChatHover()
	if m.chat != nil {
		m.chat.ClearMessageFocus()
	}
	job := m.sessionJobs[index]
	m.dialog.CloseDialog(dialog.JobOutputID)
	d := dialog.NewJobOutput(m.com, job)
	m.dialog.OpenDialog(d)
	return d.Load()
}

// defaultKeyboardJobIndex picks the first running job, or the first job when
// none is running, so Enter on a focused sidebar opens a job with the
// keyboard.
func (m *UI) defaultKeyboardJobIndex() int {
	if len(m.sessionJobs) == 0 {
		return -1
	}
	for i, job := range m.sessionJobs {
		if job.Status == workspace.JobStatusRunning {
			return i
		}
	}
	return 0
}

// setSidebarJobHover updates the highlighted job row (0-based index, cleared
// on leave), reporting whether it changed.
func (m *UI) setSidebarJobHover(index int, leave bool) bool {
	changed := false
	if m.chat != nil && m.chat.ClearHover() {
		changed = true
	}
	m.lastHover = time.Time{}
	hover := index + 1
	if leave {
		hover = 0
	}
	if hover > 0 && (index < 0 || index >= len(m.sessionJobs)) {
		hover = 0
	}
	if m.sidebarHoverFile != 0 {
		m.sidebarHoverFile = 0
		changed = true
	}
	if m.sidebarHoverSubagent != 0 {
		m.sidebarHoverSubagent = 0
		changed = true
	}
	if m.sidebarHoverGoal {
		m.sidebarHoverGoal = false
		changed = true
	}
	if hover != m.sidebarHoverJob {
		m.sidebarHoverJob = hover
		changed = true
	}
	if changed {
		m.invalidateFrames()
	}
	return changed
}
