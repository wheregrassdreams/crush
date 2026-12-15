package model

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// jobsPickerLoadedMsg delivers the refreshed job list requested by the
// Background Jobs palette entry.
type jobsPickerLoadedMsg struct {
	sessionID string
	jobs      []workspace.BackgroundJob
	err       error
}

// startBackgroundJobsPicker refreshes the session's job list off the update
// loop and opens a picker, a single job, or an honest warning.
func (m *UI) startBackgroundJobsPicker() tea.Cmd {
	if m.session == nil || strings.TrimSpace(m.session.ID) == "" {
		return util.ReportWarn("Start a conversation to view background jobs.")
	}
	if m.com == nil || m.com.Workspace == nil {
		return util.ReportWarn("Background jobs are not available: no workspace is connected.")
	}
	host, ok := m.com.Workspace.(workspace.JobHost)
	if !ok {
		return util.ReportWarn("Background jobs are not available for the connected agent.")
	}
	sessionID := m.session.ID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sidebarJobFetchTimeout)
		defer cancel()
		if err := host.RefreshJobs(ctx, sessionID); err != nil {
			return jobsPickerLoadedMsg{sessionID: sessionID, err: err}
		}
		return jobsPickerLoadedMsg{sessionID: sessionID, jobs: host.Jobs(sessionID)}
	}
}

// handleJobsPickerLoaded opens the job picker or the single job from a
// refreshed snapshot, and warns when the host has nothing to show.
func (m *UI) handleJobsPickerLoaded(msg jobsPickerLoadedMsg) tea.Cmd {
	if m.session == nil || msg.sessionID != m.session.ID {
		return nil
	}
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			return nil
		}
		if errors.Is(msg.err, sideband.ErrFeatureUnavailable) {
			return util.ReportWarn("Background jobs are not available for the connected agent.")
		}
		return util.ReportWarn("Could not load background jobs: " + util.FormatError(msg.err))
	}
	m.sessionJobs = msg.jobs
	switch len(msg.jobs) {
	case 0:
		return util.ReportWarn("No background jobs for this session.")
	case 1:
		return m.clickSidebarJob(0)
	default:
		entries := make([]dialog.PickerEntry, 0, len(msg.jobs))
		for _, job := range msg.jobs {
			entries = append(entries, dialog.PickerEntry{
				ID:     job.JobID,
				Title:  jobPickerTitle(job),
				Detail: jobPickerDetail(job, m.now()),
				Action: dialog.ActionOpenBackgroundJob{JobID: job.JobID},
			})
		}
		m.dialog.CloseDialog(dialog.PickerID)
		m.dialog.OpenDialog(dialog.NewPicker(m.com, "Background Jobs", entries))
		return nil
	}
}

// openBackgroundJobByID opens the output overlay for a job chosen in the
// picker, resolving against the current cache or a fresh host read.
func (m *UI) openBackgroundJobByID(jobID string) tea.Cmd {
	if m.session == nil || strings.TrimSpace(jobID) == "" {
		return util.ReportWarn("That background job is no longer available.")
	}
	for i, job := range m.sessionJobs {
		if job.JobID == jobID {
			return m.clickSidebarJob(i)
		}
	}
	if jobs := m.loadSessionJobs(m.session.ID); len(jobs) > 0 {
		m.sessionJobs = jobs
		for i, job := range jobs {
			if job.JobID == jobID {
				return m.clickSidebarJob(i)
			}
		}
	}
	return util.ReportWarn("That background job is no longer available.")
}

// startAgentsPicker opens the subagent picker, a single transcript, or an
// honest warning for the current session.
func (m *UI) startAgentsPicker() tea.Cmd {
	if m.session == nil || strings.TrimSpace(m.session.ID) == "" {
		return util.ReportWarn("Start a conversation to view agents.")
	}
	if m.com == nil || m.com.Workspace == nil {
		return util.ReportWarn("Subagents are not available: no workspace is connected.")
	}
	if _, ok := m.com.Workspace.(workspace.SubagentHost); !ok {
		return util.ReportWarn("Subagents are not available for the connected agent.")
	}
	m.sessionSubagents = m.loadSessionSubagents(m.session.ID)
	switch len(m.sessionSubagents) {
	case 0:
		return util.ReportWarn("No subagents in this session.")
	case 1:
		return m.clickSidebarSubagent(0)
	default:
		entries := make([]dialog.PickerEntry, 0, len(m.sessionSubagents))
		for _, subagent := range m.sessionSubagents {
			entries = append(entries, dialog.PickerEntry{
				ID:     subagent.SessionID,
				Title:  subagentPickerTitle(subagent),
				Detail: subagentPickerDetail(subagent),
				Action: dialog.ActionOpenSubagent{SessionID: subagent.SessionID},
			})
		}
		m.dialog.CloseDialog(dialog.PickerID)
		m.dialog.OpenDialog(dialog.NewPicker(m.com, "Agents", entries))
		return nil
	}
}

// openSubagentByID opens the transcript or session for a child chosen in the
// picker, using the same preflight and honest warnings as a sidebar click.
func (m *UI) openSubagentByID(sessionID string) tea.Cmd {
	if m.session == nil || strings.TrimSpace(sessionID) == "" {
		return util.ReportWarn("That subagent is no longer available.")
	}
	for i, subagent := range m.sessionSubagents {
		if subagent.SessionID == sessionID {
			return m.clickSidebarSubagent(i)
		}
	}
	m.sessionSubagents = m.loadSessionSubagents(m.session.ID)
	for i, subagent := range m.sessionSubagents {
		if subagent.SessionID == sessionID {
			return m.clickSidebarSubagent(i)
		}
	}
	return util.ReportWarn("That subagent is no longer available.")
}

// jobPickerTitle names a job the way the sidebar does.
func jobPickerTitle(job workspace.BackgroundJob) string {
	for _, candidate := range []string{job.Label, job.Kind, job.JobID} {
		if label := strings.TrimSpace(candidate); label != "" {
			return label
		}
	}
	return "job"
}

// jobPickerDetail summarizes one job's status for the picker row.
func jobPickerDetail(job workspace.BackgroundJob, now time.Time) string {
	detail := jobStateLabel(job.Status)
	if progress := strings.TrimSpace(job.Progress); progress != "" {
		detail += " · " + progress
	}
	if elapsed := jobStateElapsed(job, now); elapsed != "" {
		detail += " · " + elapsed
	}
	return detail
}

// subagentPickerTitle names a child the way the sidebar does.
func subagentPickerTitle(subagent workspace.Subagent) string {
	for _, candidate := range []string{subagent.Title, subagent.Description, subagent.SessionID} {
		if label := strings.TrimSpace(candidate); label != "" {
			return label
		}
	}
	return "subagent"
}

// subagentPickerDetail summarizes a child's state and role for its picker
// row.
func subagentPickerDetail(subagent workspace.Subagent) string {
	detail := subagentStateLabel(subagent.State)
	if description := strings.TrimSpace(subagent.Description); description != "" && description != strings.TrimSpace(subagent.Title) {
		detail += " · " + description
	}
	return detail
}
