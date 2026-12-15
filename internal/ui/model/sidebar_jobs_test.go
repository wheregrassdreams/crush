package model

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

type jobOutputCall struct {
	jobID  string
	offset int64
}

type jobWorkspace struct {
	*testWorkspace

	mu           sync.Mutex
	jobs         []workspace.BackgroundJob
	subagents    []workspace.Subagent
	outputs      map[string][]workspace.JobOutputChunk
	outputErr    error
	killErr      error
	outputCalls  []jobOutputCall
	killCalls    []string
	refreshCalls []string
	refreshErr   error
}

func newJobWorkspace(jobs ...workspace.BackgroundJob) *jobWorkspace {
	return &jobWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}},
		jobs:          jobs,
		outputs:       make(map[string][]workspace.JobOutputChunk),
	}
}

func (w *jobWorkspace) setJobs(jobs ...workspace.BackgroundJob) {
	w.mu.Lock()
	w.jobs = jobs
	w.mu.Unlock()
}

func (w *jobWorkspace) Jobs(sessionID string) []workspace.BackgroundJob {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []workspace.BackgroundJob
	for _, job := range w.jobs {
		if job.SessionID == "" || sessionID == "" || job.SessionID == sessionID {
			out = append(out, job)
		}
	}
	return out
}

func (w *jobWorkspace) Subagents(string) []workspace.Subagent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]workspace.Subagent(nil), w.subagents...)
}

func (w *jobWorkspace) RefreshJobs(_ context.Context, sessionID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshCalls = append(w.refreshCalls, sessionID)
	return w.refreshErr
}

func (w *jobWorkspace) JobOutput(_ context.Context, jobID string, offset int64) (workspace.JobOutput, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outputCalls = append(w.outputCalls, jobOutputCall{jobID: jobID, offset: offset})
	if w.outputErr != nil {
		return workspace.JobOutput{}, w.outputErr
	}
	var job workspace.BackgroundJob
	for _, candidate := range w.jobs {
		if candidate.JobID == jobID {
			job = candidate
			break
		}
	}
	return workspace.JobOutput{
		JobID:  jobID,
		Chunks: append([]workspace.JobOutputChunk(nil), w.outputs[jobID]...),
		Next:   int64(len(w.outputs[jobID])),
		Job:    job,
	}, nil
}

func (w *jobWorkspace) KillJob(_ context.Context, jobID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.killCalls = append(w.killCalls, jobID)
	return w.killErr
}

var (
	_ workspace.JobHost      = (*jobWorkspace)(nil)
	_ workspace.SubagentHost = (*jobWorkspace)(nil)
)

func newJobsUI(t *testing.T, jobs []workspace.BackgroundJob, files []SessionFile, subs []workspace.Subagent) (*UI, *jobWorkspace) {
	t.Helper()
	ws := newJobWorkspace(jobs...)
	ws.subagents = subs
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess", Title: "Demo"}
	u.sessionJobs = u.loadSessionJobs("sess")
	u.sessionFiles = files
	u.sessionSubagents = subs
	u.mouseHover = true
	u.focus = uiFocusSidebar
	u.updateLayoutAndSize()
	_ = u.View()
	return u, ws
}

func jobArea(t *testing.T, u *UI, index int) sidebarJobArea {
	t.Helper()
	for _, area := range u.sidebarJobAreas {
		if area.index == index {
			return area
		}
	}
	t.Fatalf("no visible job area for index %d", index)
	return sidebarJobArea{}
}

func openJobDialog(t *testing.T, u *UI, index int) *dialog.JobOutput {
	t.Helper()
	d := dialog.NewJobOutput(u.com, u.sessionJobs[index])
	u.dialog.OpenDialog(d)
	u.handleDialogMsg(d.Load()())
	return d
}

func TestSidebarJobsRendersStatesCountAndUpdates(t *testing.T) {
	t.Parallel()

	started := time.Now().Add(-2 * time.Second)
	jobs := []workspace.BackgroundJob{
		{JobID: "bash-1", SessionID: "sess", Kind: "bash", Label: "npm test", Status: workspace.JobStatusRunning, StartedAt: started, Progress: "3/10", HasOutput: true},
		{JobID: "bash-2", SessionID: "sess", Kind: "bash", Label: "build", Status: workspace.JobStatusCompleted, StartedAt: started, FinishedAt: started.Add(time.Second)},
		{JobID: "bash-3", SessionID: "sess", Kind: "bash", Label: "deploy", Status: workspace.JobStatusFailed, Detail: "exit 1"},
		{JobID: "bash-4", SessionID: "sess", Kind: "bash", Label: "old", Status: workspace.JobStatusKilled},
		{JobID: "bash-5", SessionID: "sess", Kind: "bash", Label: "mystery", Status: workspace.JobStatusUnknown},
	}
	u, ws := newJobsUI(t, jobs, nil, nil)
	rendered := ansi.Strip(u.sidebarContent)
	require.Contains(t, rendered, "Jobs (5)")
	for _, label := range []string{"npm test", "build", "deploy", "old", "mystery"} {
		require.Contains(t, rendered, label)
	}
	for _, state := range []string{"running", "completed", "failed", "killed", "unknown"} {
		require.Contains(t, rendered, state)
	}
	require.Contains(t, rendered, "3/10")
	require.Contains(t, rendered, "2s")
	require.Len(t, u.sidebarJobAreas, 5)
	require.Len(t, u.sidebarJobRows, 5)
	for i, row := range u.sidebarJobRows {
		require.Equal(t, i, row.index)
	}
	for _, line := range strings.Split(ansi.Strip(u.jobsInfo(30, 6)), "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), 30, "row exceeds sidebar width: %q", line)
	}

	// Workspace update events refresh the rows from the host cache.
	ws.setJobs(workspace.BackgroundJob{
		JobID: "bash-1", SessionID: "sess", Kind: "bash", Label: "npm test", Status: workspace.JobStatusCompleted, StartedAt: started,
	})
	u.Update(workspace.JobsUpdate{SessionID: "sess"})
	require.Len(t, u.sessionJobs, 1)
	require.Equal(t, workspace.JobStatusCompleted, u.sessionJobs[0].Status)
	_ = u.View()
	rendered = ansi.Strip(u.sidebarContent)
	require.Contains(t, rendered, "Jobs (1)")
	require.Contains(t, rendered, "completed")
	require.NotContains(t, rendered, "deploy")

	// An update for another session does not clobber the current rows.
	ws.setJobs()
	u.Update(workspace.JobsUpdate{SessionID: "other"})
	require.Len(t, u.sessionJobs, 1)
}

func TestSidebarJobsHiddenWhenAbsentOrEmpty(t *testing.T) {
	t.Parallel()

	u, _ := newJobsUI(t, nil, []SessionFile{{Path: "/tmp/crush-test/a.go"}}, nil)
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Jobs")
	require.Empty(t, u.jobsInfo(30, 6))
	require.Empty(t, u.sidebarJobRows)

	// A workspace without JobHost also yields no section and no error.
	plain := newFrameTestUI(t)
	plain.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	plain.session = &session.Session{ID: "sess"}
	require.Nil(t, plain.loadSessionJobs("sess"))
	require.Nil(t, plain.refreshSessionJobs("sess"))
	plain.updateLayoutAndSize()
	_ = plain.View()
	require.NotContains(t, ansi.Strip(plain.sidebarContent), "Jobs")

	// A host with no jobs after an empty update clears an existing section.
	jobs := []workspace.BackgroundJob{{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusRunning}}
	u, ws := newJobsUI(t, jobs, nil, nil)
	require.Contains(t, ansi.Strip(u.sidebarContent), "Jobs (1)")
	ws.setJobs()
	u.Update(workspace.JobsUpdate{SessionID: "sess"})
	require.Empty(t, u.sessionJobs)
	_ = u.View()
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Jobs")
}

func TestSidebarJobsMouseGeometryHoverAndNoInterference(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{
		{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusRunning, StartedAt: time.Now().Add(-time.Second)},
		{JobID: "bash-2", SessionID: "sess", Label: "build", Status: workspace.JobStatusCompleted},
	}
	subs := []workspace.Subagent{{SessionID: "c1", Title: "Explore parser", State: workspace.SubagentWorking}}
	files := []SessionFile{
		{Path: "/tmp/crush-test/a.go", Additions: 1},
		{Path: "/tmp/crush-test/b.go", Deletions: 1},
	}
	u, _ := newJobsUI(t, jobs, files, subs)
	_ = u.View()
	require.NotEmpty(t, u.sidebarJobAreas)
	require.NotEmpty(t, u.sidebarFileRows)
	require.NotEmpty(t, u.sidebarSubagentAreas)

	// File geometry stays aligned even with Agents and Jobs above files.
	lines := strings.Split(u.sidebarContent, "\n")
	require.Contains(t, lines[u.sidebarFileRows[0]], "a.go")
	require.Less(t, u.sidebarFileRows[0], len(lines))
	hidden, _ := newJobsUI(t, nil, files, nil)
	require.Less(t, hidden.sidebarFileRows[0], u.sidebarFileRows[0],
		"adding a Jobs section pushes files down without corrupting their rows")

	// Hovering a job row highlights only that row and keeps layout fixed.
	before := u.View()
	area := jobArea(t, u, 1)
	pt := image.Pt(area.rect.Min.X+2, area.rect.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: pt.X, Y: pt.Y}))
	require.Equal(t, 2, u.sidebarHoverJob)
	require.Zero(t, u.sidebarHoverFile)
	require.Zero(t, u.sidebarHoverSubagent)
	require.Equal(t, "sidebar-job-1", u.router().Hovered())
	hovered := u.View()
	require.NotEqual(t, before.Content, hovered.Content, "hover must repaint the job row")
	require.Equal(t, strings.Count(before.Content, "\n"), strings.Count(hovered.Content, "\n"),
		"hover must not change layout height")
	require.Equal(t, trimANSI(before.Content), trimANSI(hovered.Content),
		"hover must change styling only")

	// Job geometry is clipped to the visible content when scrolled.
	u.sidebarOffset = 1
	_ = u.View()
	for _, a := range u.sidebarJobAreas {
		require.True(t, a.rect.In(u.sidebarContentRect))
		require.Positive(t, a.rect.Dy())
		require.Equal(t, a.index, u.sidebarJobAt(a.rect.Min.X+1, a.rect.Min.Y))
	}
	u.sidebarOffset = 0
	_ = u.View()

	// File hover still wins and clears the job highlight.
	fileLine := u.sidebarFileRows[0] - u.sidebarOffset
	filePt := image.Pt(u.sidebarContentRect.Min.X+1, u.sidebarContentRect.Min.Y+fileLine)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: filePt.X, Y: filePt.Y}))
	require.Equal(t, 1, u.sidebarHoverFile)
	require.Zero(t, u.sidebarHoverJob)
	require.Equal(t, "sidebar-file-0", u.router().Hovered())

	// Subagent hover still wins and clears the job highlight.
	subArea := sidebarArea(t, u, 0)
	subPt := image.Pt(subArea.rect.Min.X+1, subArea.rect.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: subPt.X, Y: subPt.Y}))
	require.Equal(t, 1, u.sidebarHoverSubagent)
	require.Zero(t, u.sidebarHoverJob)
	require.Equal(t, "sidebar-subagent-0", u.router().Hovered())

	// Scrollbar still wins on its column over a job row.
	u.sidebarOffset = 0
	_ = u.View()
	// Make the fixture scrollable enough for a scrollbar. The sidebar must
	// still be focused for the scrollbar to stay pinned.
	files = sidebarAgentFiles(40)
	u.sessionFiles = files
	u.focus = uiFocusSidebar
	_ = u.View()
	require.False(t, u.sidebarScrollbarArea.Empty())
	job := jobArea(t, u, 0)
	overlap := image.Pt(u.sidebarScrollbarArea.Min.X, job.rect.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: overlap.X, Y: overlap.Y}))
	require.Equal(t, "sidebar-scrollbar", u.router().Hovered())
	require.Zero(t, u.sidebarHoverJob)
	require.True(t, u.sidebarScrollbarHovered)

	// Keyboard focus on the sidebar can still open a job with Enter.
	u.focus = uiFocusSidebar
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.True(t, u.dialog.ContainsDialog(dialog.JobOutputID))
}

func TestSidebarJobClickOpensOutputDialogLoadsRefreshesAndCloses(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{{
		JobID: "bash-1", SessionID: "sess", Kind: "bash", Label: "npm test",
		Status: workspace.JobStatusRunning, StartedAt: time.Now().Add(-time.Second),
	}}
	files := []SessionFile{{Path: "/tmp/crush-test/a.go"}}
	u, ws := newJobsUI(t, jobs, files, nil)
	ws.outputs["bash-1"] = []workspace.JobOutputChunk{
		{At: 0, Text: "line one\nline two", Channel: "stdout"},
	}

	area := jobArea(t, u, 0)
	focus := u.focus
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 1, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.NotNil(t, cmd)
	require.True(t, u.dialog.ContainsDialog(dialog.JobOutputID))
	require.Equal(t, focus, u.focus, "opening a job dialog must not move keyboard focus")

	loadMsgs := collectLeafMsgs(cmd)
	require.Len(t, loadMsgs, 1)
	require.Nil(t, u.handleDialogMsg(loadMsgs[0]))
	ws.mu.Lock()
	require.Equal(t, []jobOutputCall{{jobID: "bash-1", offset: 0}}, ws.outputCalls)
	ws.mu.Unlock()

	d, ok := u.dialog.Dialog(dialog.JobOutputID).(*dialog.JobOutput)
	require.True(t, ok)
	require.False(t, d.Loading())
	require.Contains(t, d.OutputText(), "line one")
	require.Contains(t, d.OutputText(), "line two")

	rendered := ansi.Strip(u.View().Content)
	require.Contains(t, rendered, "Job Output")
	require.Contains(t, rendered, "npm test")
	require.Contains(t, rendered, "running")
	require.Contains(t, rendered, "line one")
	require.Contains(t, rendered, "line two")

	// Refresh reloads output from the host and updates the dialog.
	ws.mu.Lock()
	ws.outputs["bash-1"] = []workspace.JobOutputChunk{{At: 0, Text: "fresh output", Channel: "stdout"}}
	ws.mu.Unlock()
	refreshCmd := u.handleDialogMsg(tea.KeyPressMsg{Code: 'r', Text: "r"})
	require.NotNil(t, refreshCmd)
	refreshMsgs := collectLeafMsgs(refreshCmd)
	require.Len(t, refreshMsgs, 1)
	require.Nil(t, u.handleDialogMsg(refreshMsgs[0]))
	ws.mu.Lock()
	require.Len(t, ws.outputCalls, 2)
	require.Equal(t, int64(0), ws.outputCalls[1].offset)
	ws.mu.Unlock()
	d, _ = u.dialog.Dialog(dialog.JobOutputID).(*dialog.JobOutput)
	require.Contains(t, d.OutputText(), "fresh output")

	// Escape closes the overlay.
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEsc})
	require.Nil(t, u.dialog.Dialog(dialog.JobOutputID))
}

func TestSidebarJobOutputLoadFailureWarns(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusRunning}}
	ws := newJobWorkspace(jobs...)
	ws.outputErr = errors.New("jobs.output failed: disconnected")
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess"}
	u.sessionJobs = u.loadSessionJobs("sess")

	d := openJobDialog(t, u, 0)
	require.Contains(t, d.ErrText(), "jobs.output failed")
	rendered := ansi.Strip(u.View().Content)
	require.Contains(t, rendered, "jobs.output failed")

	// The failed load action returns a warning notice.
	d2 := dialog.NewJobOutput(u.com, jobs[0])
	u.dialog.OpenDialog(d2)
	warningCmd := u.handleDialogMsg(d2.Load()())
	require.NotNil(t, warningCmd)
	info, ok := firstInfoMsg(collectLeafMsgs(warningCmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not load job output")
}
func TestSidebarJobKillCallsRPCAndFailureWarns(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusRunning}}
	u, ws := newJobsUI(t, jobs, nil, nil)
	d := openJobDialog(t, u, 0)

	// x asks for confirmation; n cancels without calling the host.
	u.handleDialogMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.Empty(t, ws.killCalls)
	u.handleDialogMsg(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Empty(t, ws.killCalls)

	// x then y requests the kill.
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	killCmd := u.handleDialogMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.NotNil(t, killCmd)
	killMsgs := collectLeafMsgs(killCmd)
	require.Len(t, killMsgs, 1)
	follow := u.handleDialogMsg(killMsgs[0])
	require.NotNil(t, follow)
	info, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, info.Type)
	require.Contains(t, info.Msg, "Stop requested")
	ws.mu.Lock()
	require.Equal(t, []string{"bash-1"}, ws.killCalls)
	ws.mu.Unlock()
	require.Equal(t, workspace.JobStatusStopping, d.Job().Status)

	// Failure warns through the status bar and stays inline in the dialog.
	ws.mu.Lock()
	ws.killErr = errors.New("JOB_NOT_FOUND: bash-1")
	ws.mu.Unlock()
	u.dialog.CloseDialog(dialog.JobOutputID)
	d = openJobDialog(t, u, 0)
	u.handleDialogMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
	killCmd = u.handleDialogMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	require.NotNil(t, killCmd)
	killMsgs = collectLeafMsgs(killCmd)
	require.Len(t, killMsgs, 1)
	follow = u.handleDialogMsg(killMsgs[0])
	require.NotNil(t, follow)
	warnInfos := collectLeafMsgs(follow)
	info, ok = firstInfoMsg(warnInfos)
	require.True(t, ok, "kill failure must warn: %#v", warnInfos)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not stop job")
	require.Contains(t, info.Msg, "JOB_NOT_FOUND")
	require.Contains(t, d.ErrText(), "JOB_NOT_FOUND")
	require.Equal(t, workspace.JobStatusRunning, d.Job().Status)

	// Completed jobs do not offer a kill.
	ws.setJobs(workspace.BackgroundJob{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusCompleted})
	ws.mu.Lock()
	ws.killCalls = nil
	ws.mu.Unlock()
	u.dialog.CloseDialog(dialog.JobOutputID)
	u.Update(workspace.JobsUpdate{SessionID: "sess"})
	u.sessionJobs = u.loadSessionJobs("sess")
	d = openJobDialog(t, u, 0)
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: 'y', Text: "y"}))
	ws.mu.Lock()
	require.Empty(t, ws.killCalls)
	ws.mu.Unlock()
}

func TestSidebarJobsNarrowWidthStaysWithinBounds(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{
		{JobID: "bash-1", SessionID: "sess", Kind: "bash", Label: "a very long running command that should truncate cleanly", Status: workspace.JobStatusRunning, Progress: "123/456", StartedAt: time.Now().Add(-75 * time.Second)},
		{JobID: "bash-2", SessionID: "sess", Kind: "bash", Label: "another-long-label", Status: workspace.JobStatusFailed, Detail: "failure detail"},
	}
	u, _ := newJobsUI(t, jobs, nil, nil)
	for _, width := range []int{12, 18, 24, 30} {
		section := u.jobsInfo(width, 6)
		require.NotEmpty(t, section)
		lines := strings.Split(ansi.Strip(section), "\n")
		for _, line := range lines {
			require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), width,
				"width %d overflowed: %q", width, line)
		}
		require.Contains(t, ansi.Strip(section), "Jobs", "width %d must keep the section heading", width)
	}

	// The full sidebar at its fixed narrow layout width also paints without
	// overflowing or dropping rows.
	u.width, u.height = 100, 30
	u.layout.sidebar = image.Rect(0, 0, 32, 24)
	u.state = uiChat
	u.focus = uiFocusSidebar
	u.updateSidebarScrollState()
	require.NotEmpty(t, u.sidebarContent)
	for _, line := range strings.Split(ansi.Strip(u.sidebarContent), "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), u.sidebarContentWidth)
	}
}

func TestSessionJobsRefreshAndCleanup(t *testing.T) {
	t.Parallel()

	ws := newJobWorkspace(workspace.BackgroundJob{JobID: "bash-1", SessionID: "sess", Label: "npm test", Status: workspace.JobStatusRunning})
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess"}
	u.sessionJobs = u.loadSessionJobs("sess")
	require.Len(t, u.sessionJobs, 1)

	cmd := u.refreshSessionJobs("sess")
	require.NotNil(t, cmd)
	msg, ok := cmd().(jobsRefreshedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	require.Equal(t, "sess", msg.sessionID)
	ws.mu.Lock()
	require.Equal(t, []string{"sess"}, ws.refreshCalls)
	ws.mu.Unlock()
	u.Update(msg)
	require.Len(t, u.sessionJobs, 1)

	// Clearing the active session clears the sidebar job rows.
	u.newSession()
	require.Nil(t, u.sessionJobs)
}
