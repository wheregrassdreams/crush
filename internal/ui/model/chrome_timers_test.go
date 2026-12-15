package model

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// newChromeTimerUI builds a chat UI with a job workspace and an injectable
// timer clock. The caller draws the first View after any layout tweaks so the
// painted timer baseline and the fake clock agree.
func newChromeTimerUI(t *testing.T, jobs []workspace.BackgroundJob, subs []workspace.Subagent, now *time.Time) (*UI, *jobWorkspace) {
	t.Helper()
	ws := newJobWorkspace(jobs...)
	ws.subagents = subs
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess", Title: "Demo"}
	u.sessionJobs = ws.Jobs("sess")
	u.sessionSubagents = subs
	u.mouseHover = true
	u.animClock.now = func() time.Time { return *now }
	u.updateLayoutAndSize()
	return u, ws
}

func TestChromeTimers_JobsSidebarElapsedTicksWithoutHoverOrBusy(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	started := base.Add(-2 * time.Second)
	jobs := []workspace.BackgroundJob{{
		JobID: "bash-1", SessionID: "sess", Label: "npm test",
		Status: workspace.JobStatusRunning, StartedAt: started,
	}}
	u, ws := newChromeTimerUI(t, jobs, nil, &now)
	require.False(t, u.isAgentBusy(), "the agent must stay idle for this test")

	initial := ansi.Strip(u.View().Content)
	require.Contains(t, initial, "running · 2s")
	require.Zero(t, u.sidebarHoverJob, "no hover is involved")

	_, _ = u.Update(neutralMsg{})
	require.True(t, u.animClock.running, "a visible running job must arm the clock")
	require.False(t, u.animClock.spinArmed, "chrome-only ticks must use the slow cadence")

	// A tick within the same displayed second must not drop the frame cache.
	hits := u.frames.hits
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	require.True(t, u.animClock.running, "chrome timer must stay armed")
	sameSecond := ansi.Strip(u.View().Content)
	require.Equal(t, hits+1, u.frames.hits, "unchanged timer text must reuse the frame")
	require.Contains(t, sameSecond, "running · 2s")

	// Crossing a displayed second invalidates the frame and repaints the row
	// without any hover event or busy agent.
	now = base.Add(time.Second)
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	require.True(t, u.animClock.running)
	updated := ansi.Strip(u.View().Content)
	require.Equal(t, hits+1, u.frames.hits, "a changed timer must drop cached frames")
	require.Contains(t, updated, "running · 3s")
	require.NotEqual(t, sameSecond, updated)

	// A completed job is static: no tick remains armed.
	ws.setJobs(workspace.BackgroundJob{
		JobID: "bash-1", SessionID: "sess", Label: "npm test",
		Status: workspace.JobStatusCompleted, StartedAt: started, FinishedAt: now.Add(time.Second),
	})
	_, _ = u.Update(workspace.JobsUpdate{SessionID: "sess"})
	require.False(t, u.animClock.running, "a completed job must stop the clock")
	require.Nil(t, u.ensureAnimating())
}

func TestChromeTimers_SubagentSidebarElapsedTicks(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	subs := []workspace.Subagent{{
		SessionID: "c1", Title: "Explore parser",
		State: workspace.SubagentWorking, StateSince: base.Add(-5 * time.Second),
	}}
	u, _ := newChromeTimerUI(t, nil, subs, &now)
	require.Contains(t, ansi.Strip(u.View().Content), "working · 5s")

	_, _ = u.Update(neutralMsg{})
	require.True(t, u.animClock.running)
	require.False(t, u.animClock.spinArmed)

	hits := u.frames.hits
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	_ = u.View()
	require.Equal(t, hits+1, u.frames.hits, "unchanged subagent timer must reuse the frame")

	now = base.Add(time.Second)
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	require.True(t, u.animClock.running)
	view := ansi.Strip(u.View().Content)
	require.Equal(t, hits+1, u.frames.hits, "changed subagent timer must repaint")
	require.Contains(t, view, "working · 6s")

	// Hiding the sidebar in compact mode stops the tick.
	u.isCompact = true
	_, _ = u.Update(neutralMsg{})
	require.False(t, u.animClock.running, "hidden sidebar timers must stop the clock")
	require.Nil(t, u.ensureAnimating())
}

func TestChromeTimers_JobOutputDialogElapsedTicksWhileOpen(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	started := base.Add(-2 * time.Second)
	jobs := []workspace.BackgroundJob{{
		JobID: "bash-1", SessionID: "sess", Label: "npm test",
		Status: workspace.JobStatusRunning, StartedAt: started,
	}}
	u, _ := newChromeTimerUI(t, jobs, nil, &now)
	// Hide the sidebar so the open dialog is the only live timer.
	u.session = nil
	d := openJobDialog(t, u, 0)
	require.False(t, d.Loading())
	require.Contains(t, ansi.Strip(u.View().Content), "running · 2s")

	_, _ = u.Update(neutralMsg{})
	require.True(t, u.animClock.running, "an open running Job Output dialog must arm the clock")
	require.False(t, u.animClock.spinArmed)

	now = base.Add(time.Second)
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	require.True(t, u.animClock.running)
	require.Contains(t, ansi.Strip(u.View().Content), "running · 3s")

	// Escape closes the dialog and stops the timer.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.Nil(t, u.dialog.Dialog(dialog.JobOutputID))
	require.False(t, u.animClock.running, "closing the job dialog must stop the clock")
	require.Nil(t, u.ensureAnimating())
}

func TestChromeTimers_CompletedJobDialogDoesNotArm(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	started := base.Add(-5 * time.Second)
	job := workspace.BackgroundJob{
		JobID: "bash-2", SessionID: "sess", Label: "build",
		Status: workspace.JobStatusCompleted, StartedAt: started, FinishedAt: started.Add(2 * time.Second),
	}
	u, _ := newChromeTimerUI(t, []workspace.BackgroundJob{job}, nil, &now)
	u.session = nil
	openJobDialog(t, u, 0)
	_, _ = u.Update(neutralMsg{})
	require.False(t, u.animClock.running)
	require.Nil(t, u.ensureAnimating())
}

func TestChromeTimers_NothingLiveArmsNothing(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	started := base.Add(-5 * time.Second)

	// A completed sidebar job and a subagent with no state timestamp are
	// static.
	completed := workspace.BackgroundJob{
		JobID: "bash-1", SessionID: "sess", Label: "build",
		Status: workspace.JobStatusCompleted, StartedAt: started, FinishedAt: started.Add(time.Second),
	}
	subs := []workspace.Subagent{{SessionID: "c1", Title: "Done", State: workspace.SubagentIdle}}
	u, _ := newChromeTimerUI(t, []workspace.BackgroundJob{completed}, subs, &now)
	_, _ = u.Update(neutralMsg{})
	require.False(t, u.animClock.running)
	require.Nil(t, u.ensureAnimating())

	// A stopping job still has a live clock.
	u.sessionJobs = []workspace.BackgroundJob{{
		JobID: "bash-2", SessionID: "sess", Label: "deploy",
		Status: workspace.JobStatusStopping, StartedAt: started,
	}}
	require.NotNil(t, u.ensureAnimating())
	require.True(t, u.animClock.running)
	_, _ = u.Update(neutralMsg{})
	require.True(t, u.animClock.running)

	// Clearing the rows stops the clock on the next update.
	u.sessionJobs = nil
	_, _ = u.Update(neutralMsg{})
	require.False(t, u.animClock.running)
}

func TestChromeTimers_FrozenGhostSpinnerDoesNotBlockChromeTimer(t *testing.T) {
	t.Parallel()

	base := time.Unix(1_800_000_000, 0)
	now := base
	u, _, bottom := newAnimTestUI(t)
	u.session = &session.Session{ID: "sess", Title: "Demo"}
	u.sessionJobs = []workspace.BackgroundJob{{
		JobID: "bash-1", SessionID: "sess", Label: "npm test",
		Status: workspace.JobStatusRunning, StartedAt: base.Add(-2 * time.Second),
	}}
	u.animClock.frozen = true
	u.animClock.now = func() time.Time { return now }
	u.updateLayoutAndSize()
	require.Contains(t, ansi.Strip(u.View().Content), "running · 2s")
	require.True(t, bottom.Spinning())

	_, _ = u.Update(neutralMsg{})
	require.True(t, u.animClock.running, "a frozen ghost spinner must not stop chrome timers")
	require.False(t, u.animClock.spinArmed, "frozen ghost spinners must not request fast frames")

	now = base.Add(time.Second)
	_, _ = u.Update(animTickMsg{gen: u.animClock.gen})
	require.Zero(t, bottom.advances, "the frozen transcript spinner must stay still")
	require.Contains(t, ansi.Strip(u.View().Content), "running · 3s")
}
