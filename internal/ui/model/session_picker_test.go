package model

import (
	"context"
	"fmt"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

type stubActionDialog struct {
	action dialog.Action
}

func (*stubActionDialog) ID() string { return "stub-action" }
func (d *stubActionDialog) HandleMsg(tea.Msg) dialog.Action {
	return d.action
}
func (*stubActionDialog) Draw(uv.Screen, uv.Rectangle) *tea.Cursor { return nil }

// dispatchDialogAction feeds one dialog action through the model's real
// action handler by opening a one-shot dialog that returns it.
func dispatchDialogAction(u *UI, action dialog.Action) tea.Cmd {
	u.dialog.CloseDialog("stub-action")
	u.dialog.OpenDialog(&stubActionDialog{action: action})
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: 'x', Text: "x"})
	u.dialog.CloseDialog("stub-action")
	return cmd
}

type pickerTestWorkspace struct {
	*transcriptSidebarWorkspace

	mu           sync.Mutex
	jobs         []workspace.BackgroundJob
	refreshErr   error
	refreshCalls []string
}

func (w *pickerTestWorkspace) Jobs(string) []workspace.BackgroundJob {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]workspace.BackgroundJob(nil), w.jobs...)
}

func (w *pickerTestWorkspace) RefreshJobs(_ context.Context, sessionID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshCalls = append(w.refreshCalls, sessionID)
	return w.refreshErr
}

func (w *pickerTestWorkspace) JobOutput(_ context.Context, jobID string, _ int64) (workspace.JobOutput, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return workspace.JobOutput{JobID: jobID}, nil
}

func (w *pickerTestWorkspace) KillJob(context.Context, string) error { return nil }

var (
	_ workspace.JobHost                = (*pickerTestWorkspace)(nil)
	_ workspace.SubagentHost           = (*pickerTestWorkspace)(nil)
	_ workspace.SubagentTranscriptHost = (*pickerTestWorkspace)(nil)
	_ workspace.SubagentControlHost    = (*pickerTestWorkspace)(nil)
)

func newSessionPickerUI(t *testing.T, jobs []workspace.BackgroundJob, subs []workspace.Subagent) (*UI, *pickerTestWorkspace) {
	t.Helper()
	base := &transcriptSidebarWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}},
		subagents:     subs,
		transcript: workspace.SubagentTranscript{
			SessionID:       "child-1",
			ParentSessionID: "parent",
			Items: []workspace.SubagentTranscriptItem{
				{Kind: workspace.SubagentTranscriptUser, Title: "User", Text: "Find the parser"},
			},
		},
	}
	ws := &pickerTestWorkspace{transcriptSidebarWorkspace: base, jobs: jobs}
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "parent", Title: "Parent"}
	u.sessionSubagents = u.loadSessionSubagents("parent")
	u.sessionJobs = u.loadSessionJobs("parent")
	u.updateLayoutAndSize()
	_ = u.View()
	return u, ws
}

func TestBackgroundJobsPaletteOpensPickerAndOutput(t *testing.T) {
	t.Parallel()

	jobs := []workspace.BackgroundJob{
		{JobID: "job-1", Label: "Build", Status: workspace.JobStatusRunning, Progress: "compiling"},
		{JobID: "job-2", Label: "Tests", Status: workspace.JobStatusCompleted, SessionID: "parent"},
	}
	u, ws := newSessionPickerUI(t, jobs, nil)

	cmd := dispatchDialogAction(u, dialog.ActionOpenBackgroundJobs{})
	require.NotNil(t, cmd)
	msgs := collectLeafMsgs(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(jobsPickerLoadedMsg)
	require.True(t, ok)
	require.NoError(t, result.err)
	require.Len(t, result.jobs, 2)
	ws.mu.Lock()
	require.Equal(t, []string{"parent"}, ws.refreshCalls)
	ws.mu.Unlock()

	_, _ = u.Update(result)
	require.True(t, u.dialog.ContainsDialog(dialog.PickerID))
	picker, ok := u.dialog.Dialog(dialog.PickerID).(*dialog.Picker)
	require.True(t, ok)
	require.Equal(t, 2, picker.Len())

	// Move to the second job and open its output overlay.
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
	cmd = u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.False(t, u.dialog.ContainsDialog(dialog.PickerID))
	jobDialog, ok := u.dialog.Dialog(dialog.JobOutputID).(*dialog.JobOutput)
	require.True(t, ok)
	require.Equal(t, "job-2", jobDialog.Job().JobID)
}

func TestBackgroundJobsPaletteSingleJobOpensDirectly(t *testing.T) {
	t.Parallel()

	u, _ := newSessionPickerUI(t, []workspace.BackgroundJob{
		{JobID: "job-1", Label: "Build", Status: workspace.JobStatusRunning},
	}, nil)
	cmd := dispatchDialogAction(u, dialog.ActionOpenBackgroundJobs{})
	result, ok := collectLeafMsgs(cmd)[0].(jobsPickerLoadedMsg)
	require.True(t, ok)
	_, next := u.Update(result)
	require.NotNil(t, next, "opening the output dialog returns its load command")
	require.False(t, u.dialog.ContainsDialog(dialog.PickerID))
	jobDialog, ok := u.dialog.Dialog(dialog.JobOutputID).(*dialog.JobOutput)
	require.True(t, ok)
	require.Equal(t, "job-1", jobDialog.Job().JobID)
}

func TestBackgroundJobsPaletteWarnsHonestly(t *testing.T) {
	t.Parallel()

	u, ws := newSessionPickerUI(t, nil, nil)
	cmd := dispatchDialogAction(u, dialog.ActionOpenBackgroundJobs{})
	result, ok := collectLeafMsgs(cmd)[0].(jobsPickerLoadedMsg)
	require.True(t, ok)
	_, next := u.Update(result)
	info, ok := firstInfoMsg(collectLeafMsgs(next))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "No background jobs for this session")

	ws.mu.Lock()
	ws.refreshErr = fmt.Errorf("%w: jobs", sideband.ErrFeatureUnavailable)
	ws.mu.Unlock()
	cmd = dispatchDialogAction(u, dialog.ActionOpenBackgroundJobs{})
	result, ok = collectLeafMsgs(cmd)[0].(jobsPickerLoadedMsg)
	require.True(t, ok)
	require.Error(t, result.err)
	_, next = u.Update(result)
	info, ok = firstInfoMsg(collectLeafMsgs(next))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Background jobs are not available for the connected agent")

	ws.mu.Lock()
	ws.refreshErr = fmt.Errorf("transport failed")
	ws.mu.Unlock()
	cmd = dispatchDialogAction(u, dialog.ActionOpenBackgroundJobs{})
	result, ok = collectLeafMsgs(cmd)[0].(jobsPickerLoadedMsg)
	require.True(t, ok)
	_, next = u.Update(result)
	info, ok = firstInfoMsg(collectLeafMsgs(next))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not load background jobs")
	require.Contains(t, info.Msg, "transport failed")

	// Without a session the action explains what to do instead.
	empty := newFrameTestUI(t)
	empty.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	empty.session = nil
	cmd = dispatchDialogAction(empty, dialog.ActionOpenBackgroundJobs{})
	info, ok = firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Start a conversation to view background jobs")
}

func TestAgentsPaletteOpensPickerAndTranscript(t *testing.T) {
	t.Parallel()

	subs := []workspace.Subagent{
		{SessionID: "child-1", Title: "Explore parser", Description: "Reads source", State: workspace.SubagentWorking, CanReadTranscript: true, CanPrompt: true},
		{SessionID: "child-2", Title: "Write tests", State: workspace.SubagentIdle, CanReadTranscript: true},
	}
	u, ws := newSessionPickerUI(t, nil, subs)
	cmd := dispatchDialogAction(u, dialog.ActionOpenAgents{})
	require.Nil(t, cmd)
	require.True(t, u.dialog.ContainsDialog(dialog.PickerID))
	picker, ok := u.dialog.Dialog(dialog.PickerID).(*dialog.Picker)
	require.True(t, ok)
	require.Equal(t, 2, picker.Len())

	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown}))
	cmd = u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.False(t, u.dialog.ContainsDialog(dialog.PickerID))
	transcript, ok := u.dialog.Dialog(dialog.SubagentTranscriptID).(*dialog.SubagentTranscript)
	require.True(t, ok)
	require.Equal(t, "child-2", transcript.Subagent().SessionID)
	msgs := collectLeafMsgs(cmd)
	require.NotEmpty(t, msgs)
	_, _ = u.Update(msgs[0])
	require.False(t, transcript.Loading())
	require.Contains(t, transcript.TranscriptText(), "Find the parser")
	ws.mu.Lock()
	require.Equal(t, []string{"parent/child-2@0"}, ws.reads)
	ws.mu.Unlock()
}

func TestAgentsPaletteSingleAndEmptyAndUnavailableWarn(t *testing.T) {
	t.Parallel()

	// One subagent opens its transcript directly.
	u, _ := newSessionPickerUI(t, nil, []workspace.Subagent{
		{SessionID: "child-1", Title: "Explore parser", State: workspace.SubagentIdle, CanReadTranscript: true},
	})
	cmd := dispatchDialogAction(u, dialog.ActionOpenAgents{})
	require.False(t, u.dialog.ContainsDialog(dialog.PickerID))
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID))
	require.NotNil(t, cmd)

	// No subagents warns instead of opening an empty picker.
	empty, _ := newSessionPickerUI(t, nil, nil)
	cmd = dispatchDialogAction(empty, dialog.ActionOpenAgents{})
	info, ok := firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "No subagents in this session")

	// A workspace without SubagentHost reports the capability honestly.
	noHost := newFrameTestUI(t)
	noHost.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	noHost.session = &session.Session{ID: "parent", Title: "Parent"}
	cmd = dispatchDialogAction(noHost, dialog.ActionOpenAgents{})
	info, ok = firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Subagents are not available for the connected agent")
}
