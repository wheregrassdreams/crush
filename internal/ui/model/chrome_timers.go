package model

import (
	"strings"
	"time"

	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// now returns the timer clock used for chrome elapsed labels. During Draw it
// returns the time captured for that frame so painted output and the change
// signature always match.
func (m *UI) now() time.Time {
	if m.frameNowSet {
		return m.frameNow
	}
	return m.animClock.clock()
}

// syncClock points components that only hold Common at the UI's timer clock.
func (m *UI) syncClock() {
	if m.com != nil {
		m.com.Clock = m.now
	}
}

// jobTimerLive reports whether job is an active job whose elapsed label
// changes with wall time. Completed, failed, and killed jobs with a finish
// stamp are static.
func jobTimerLive(job workspace.BackgroundJob) bool {
	if job.StartedAt.IsZero() || !job.FinishedAt.IsZero() {
		return false
	}
	return job.Status == workspace.JobStatusRunning || job.Status == workspace.JobStatusStopping
}

// chromeTimerSignature returns the current text of every visible chrome
// elapsed timer, or "" when none is live and ticking. Comparing this on each
// tick lets the shared clock reuse memoized frames until a displayed second
// actually changes.
func (m *UI) chromeTimerSignature(now time.Time) string {
	if m.state != uiChat {
		return ""
	}
	var b strings.Builder
	if m.session != nil && !m.isCompact {
		for _, job := range m.sessionJobs {
			if !jobTimerLive(job) {
				continue
			}
			b.WriteString("job:")
			b.WriteString(job.JobID)
			b.WriteByte('=')
			b.WriteString(jobStateElapsed(job, now))
			b.WriteByte('\n')
		}
		for _, subagent := range m.sessionSubagents {
			if subagent.StateSince.IsZero() {
				continue
			}
			b.WriteString("agent:")
			b.WriteString(subagent.SessionID)
			b.WriteByte('=')
			b.WriteString(subagentElapsed(subagent, now))
			b.WriteByte('\n')
		}
	}
	if m.dialog != nil {
		if d, ok := m.dialog.Dialog(dialog.JobOutputID).(*dialog.JobOutput); ok {
			if elapsed, live := d.LiveElapsed(now); live {
				b.WriteString("job-output=")
				b.WriteString(elapsed)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// chromeTimersLive reports whether any visible chrome elapsed timer needs
// the shared clock to keep ticking.
func (m *UI) chromeTimersLive(now time.Time) bool {
	return m.chromeTimerSignature(now) != ""
}
