package dialog

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

type jobDialogWorkspace struct {
	workspace.Workspace

	mu        sync.Mutex
	chunks    []workspace.JobOutputChunk
	outputErr error
	killErr   error
	outputs   []string
	kills     []string
}

func (w *jobDialogWorkspace) Jobs(string) []workspace.BackgroundJob { return nil }

func (w *jobDialogWorkspace) RefreshJobs(context.Context, string) error { return nil }

func (w *jobDialogWorkspace) JobOutput(_ context.Context, jobID string, offset int64) (workspace.JobOutput, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outputs = append(w.outputs, fmt.Sprintf("%s@%d", jobID, offset))
	if w.outputErr != nil {
		return workspace.JobOutput{}, w.outputErr
	}
	return workspace.JobOutput{
		JobID:  jobID,
		Chunks: append([]workspace.JobOutputChunk(nil), w.chunks...),
		Job: workspace.BackgroundJob{
			JobID:     jobID,
			Label:     "npm test",
			Status:    workspace.JobStatusRunning,
			StartedAt: time.Now().Add(-2 * time.Second),
		},
	}, nil
}

func (w *jobDialogWorkspace) KillJob(_ context.Context, jobID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.kills = append(w.kills, jobID)
	return w.killErr
}

func newJobDialog(t *testing.T, job workspace.BackgroundJob) (*JobOutput, *jobDialogWorkspace, *common.Common) {
	t.Helper()
	com := newHoverCommon()
	ws := &jobDialogWorkspace{}
	com.Workspace = ws
	return NewJobOutput(com, job), ws, com
}

func TestJobOutputDialogLoadsDisplaysScrollsRefreshesAndCloses(t *testing.T) {
	t.Parallel()

	job := workspace.BackgroundJob{
		JobID: "bash-1", Label: "npm test", Status: workspace.JobStatusRunning,
		Progress: "3/10", StartedAt: time.Now().Add(-2 * time.Second),
	}
	d, ws, _ := newJobDialog(t, job)
	require.Equal(t, JobOutputID, d.ID())
	require.True(t, d.Loading())

	lines := make([]string, 30)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %02d", i)
	}
	ws.chunks = []workspace.JobOutputChunk{{At: 0, Text: strings.Join(lines, "\n"), Channel: "stdout"}}
	require.Nil(t, d.HandleMsg(d.Load()()))
	require.False(t, d.Loading())
	require.Contains(t, d.OutputText(), "line 00")
	require.Contains(t, d.OutputText(), "line 29")
	require.Equal(t, []string{"bash-1@0"}, ws.outputs)

	area := image.Rect(0, 0, 90, 26)
	scr := uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	text := screenText(scr)
	require.Contains(t, text, "Job Output")
	require.Contains(t, text, "npm test")
	require.Contains(t, text, "running")
	require.Contains(t, text, "3/10")
	require.Contains(t, text, "line 00")
	require.NotContains(t, text, "line 29", "long output must start at the top and scroll")

	// The wheel scrolls the output viewport.
	d.HandleMsg(common.CoalescedWheelMsg{Mouse: tea.Mouse{X: 10, Y: 10}, DeltaY: 20})
	scr = uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	text = screenText(scr)
	require.Contains(t, text, "line 29")
	require.NotContains(t, text, "line 00")

	// Home/End and page keys move the scroll offset.
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyHome})
	require.Zero(t, d.scroll)
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnd})
	require.Equal(t, d.maxScroll, d.scroll)
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyPgUp})
	require.Less(t, d.scroll, d.maxScroll)

	// Refresh reloads output from offset zero.
	ws.mu.Lock()
	ws.chunks = []workspace.JobOutputChunk{{At: 0, Text: "fresh output", Channel: "stdout"}}
	ws.mu.Unlock()
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'r', Text: "r"})
	cmd, ok := action.(ActionCmd)
	require.True(t, ok)
	require.True(t, d.Loading())
	require.Nil(t, d.HandleMsg(cmd.Cmd()))
	require.False(t, d.Loading())
	require.Contains(t, d.OutputText(), "fresh output")
	ws.mu.Lock()
	require.Equal(t, []string{"bash-1@0", "bash-1@0"}, ws.outputs)
	ws.mu.Unlock()

	// Escape closes; a backdrop click also closes.
	require.IsType(t, ActionClose{}, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
	scr = uv.NewScreenBuffer(90, 26)
	d.Draw(scr, area)
	require.IsType(t, ActionClose{}, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))
}

func TestJobOutputDialogLoadErrorShowsInlineAndWarns(t *testing.T) {
	t.Parallel()

	job := workspace.BackgroundJob{JobID: "bash-1", Label: "npm test", Status: workspace.JobStatusRunning}
	d, ws, _ := newJobDialog(t, job)
	ws.outputErr = errors.New("rpc failed")
	action := d.HandleMsg(d.Load()())
	cmd, ok := action.(ActionCmd)
	require.True(t, ok)
	info, ok := cmd.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not load job output")
	require.Contains(t, d.ErrText(), "rpc failed")
	require.False(t, d.Loading())

	scr := uv.NewScreenBuffer(90, 26)
	d.Draw(scr, image.Rect(0, 0, 90, 26))
	require.Contains(t, screenText(scr), "rpc failed")
}

func TestJobOutputDialogKillConfirmationAndWarnings(t *testing.T) {
	t.Parallel()

	job := workspace.BackgroundJob{JobID: "bash-1", Label: "npm test", Status: workspace.JobStatusRunning}
	d, ws, _ := newJobDialog(t, job)
	require.Nil(t, d.HandleMsg(d.Load()()))

	// x arms confirmation and n cancels without calling the host.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	require.True(t, d.killAsked)
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'n', Text: "n"}))
	require.False(t, d.killAsked)
	require.Empty(t, ws.kills)

	// x then y requests the kill through jobs.kill.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cmd, ok := action.(ActionCmd)
	require.True(t, ok)
	killMsg := cmd.Cmd()
	require.Equal(t, []string{"bash-1"}, ws.kills)
	infoAction, ok := d.HandleMsg(killMsg).(ActionCmd)
	require.True(t, ok)
	info, ok := infoAction.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, info.Type)
	require.Contains(t, info.Msg, "Stop requested")
	require.Equal(t, workspace.JobStatusStopping, d.Job().Status)

	// Failure warns and leaves the job running with the error visible.
	failing, failWS, _ := newJobDialog(t, workspace.BackgroundJob{
		JobID: "bash-1", Label: "npm test", Status: workspace.JobStatusRunning,
	})
	require.Nil(t, failing.HandleMsg(failing.Load()()))
	failWS.killErr = errors.New("JOB_NOT_FOUND: bash-1")
	require.Nil(t, failing.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	action = failing.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cmd, ok = action.(ActionCmd)
	require.True(t, ok)
	warnAction, ok := failing.HandleMsg(cmd.Cmd()).(ActionCmd)
	require.True(t, ok)
	info, ok = warnAction.Cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not stop job")
	require.Contains(t, info.Msg, "JOB_NOT_FOUND")
	require.Contains(t, failing.ErrText(), "JOB_NOT_FOUND")
	require.Equal(t, workspace.JobStatusRunning, failing.Job().Status)

	// A finished job does not arm the kill confirmation.
	finished, _, _ := newJobDialog(t, workspace.BackgroundJob{
		JobID: "bash-2", Label: "build", Status: workspace.JobStatusCompleted,
	})
	require.Nil(t, finished.HandleMsg(tea.KeyPressMsg{Code: 'x', Text: "x"}))
	require.False(t, finished.killAsked)
}

func TestJobOutputDialogNarrowWidthFitsArea(t *testing.T) {
	t.Parallel()

	job := workspace.BackgroundJob{
		JobID: "bash-1", Label: "a very long job label that needs truncation",
		Status: workspace.JobStatusFailed, Detail: "terminal reason that is long",
	}
	d, ws, _ := newJobDialog(t, job)
	ws.chunks = []workspace.JobOutputChunk{{
		At: 0, Text: strings.Repeat("long output line ", 12), Channel: "stdout",
	}}
	require.Nil(t, d.HandleMsg(d.Load()()))

	area := image.Rect(0, 0, 24, 12)
	scr := uv.NewScreenBuffer(24, 12)
	require.Nil(t, d.Draw(scr, area))
	text := screenText(scr)
	require.Contains(t, text, "Job Output")
	for _, line := range strings.Split(text, "\n") {
		require.LessOrEqual(t, len([]rune(strings.TrimRight(line, " "))), 24)
	}

	// A tiny area must still draw without panicking.
	tiny := uv.NewScreenBuffer(8, 4)
	require.Nil(t, d.Draw(tiny, image.Rect(0, 0, 8, 4)))
	require.NotEmpty(t, screenText(tiny))
}
