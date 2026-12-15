package model

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

type goalControlCall struct {
	sessionID string
	action    workspace.GoalAction
	params    workspace.GoalControlParams
}

type goalWorkspace struct {
	*testWorkspace

	mu           sync.Mutex
	goals        map[string]workspace.Goal
	available    bool
	controlCalls []goalControlCall
	controlErr   error
}

func newGoalWorkspace(goals ...workspace.Goal) *goalWorkspace {
	ws := &goalWorkspace{
		testWorkspace: &testWorkspace{cfg: &config.Config{}},
		goals:         make(map[string]workspace.Goal),
		available:     true,
	}
	for _, goal := range goals {
		ws.goals["sess"] = goal
	}
	return ws
}

func (w *goalWorkspace) Goals(sessionID string) (workspace.Goal, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	goal, ok := w.goals[sessionID]
	return goal, ok
}

func (w *goalWorkspace) GoalsAvailable() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.available
}

func (w *goalWorkspace) setAvailable(available bool) {
	w.mu.Lock()
	w.available = available
	w.mu.Unlock()
}

func (w *goalWorkspace) setGoal(sessionID string, goal *workspace.Goal) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if goal == nil {
		delete(w.goals, sessionID)
		return
	}
	w.goals[sessionID] = *goal
}

func (w *goalWorkspace) ControlGoal(_ context.Context, sessionID string, action workspace.GoalAction, params workspace.GoalControlParams) (workspace.Goal, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.controlCalls = append(w.controlCalls, goalControlCall{
		sessionID: sessionID,
		action:    action,
		params:    params,
	})
	if w.controlErr != nil {
		return workspace.Goal{}, w.controlErr
	}
	current, ok := w.goals[sessionID]
	switch action {
	case workspace.GoalActionCreate:
		objective := ""
		if params.Objective != nil {
			objective = *params.Objective
		}
		current = workspace.Goal{
			ID:            "goal-1",
			Revision:      1,
			Objective:     objective,
			Phase:         workspace.GoalPhaseActive,
			Activation:    workspace.GoalActivationArmed,
			MaxGoalRounds: valueOrZero(params.MaxGoalRounds),
		}
		w.goals[sessionID] = current
	case workspace.GoalActionEdit:
		if !ok {
			return workspace.Goal{}, errors.New("GOAL_NOT_FOUND")
		}
		if params.Objective != nil {
			current.Objective = *params.Objective
		}
		if params.MaxGoalRounds != nil {
			current.MaxGoalRounds = *params.MaxGoalRounds
		}
		current.Revision++
		w.goals[sessionID] = current
	case workspace.GoalActionPause:
		if !ok {
			return workspace.Goal{}, errors.New("GOAL_NOT_FOUND")
		}
		current.Phase = workspace.GoalPhasePaused
		current.Activation = workspace.GoalActivationDisarmed
		current.Revision++
		w.goals[sessionID] = current
	case workspace.GoalActionResume:
		if !ok {
			return workspace.Goal{}, errors.New("GOAL_NOT_FOUND")
		}
		current.Phase = workspace.GoalPhaseActive
		current.Activation = workspace.GoalActivationArmed
		current.Revision++
		w.goals[sessionID] = current
	case workspace.GoalActionComplete:
		if !ok {
			return workspace.Goal{}, errors.New("GOAL_NOT_FOUND")
		}
		current.Phase = workspace.GoalPhaseComplete
		current.Activation = workspace.GoalActivationDisarmed
		current.Revision++
		w.goals[sessionID] = current
	case workspace.GoalActionClear:
		delete(w.goals, sessionID)
		return workspace.Goal{}, nil
	default:
		return workspace.Goal{}, errors.New("unsupported action")
	}
	return current, nil
}

func valueOrZero(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

var (
	_ workspace.GoalHost              = (*goalWorkspace)(nil)
	_ workspace.NativizedCommandsHost = (*goalWorkspace)(nil)
)

func (w *goalWorkspace) NativizedCommands() []string {
	if w.GoalsAvailable() {
		return []string{"goal"}
	}
	return nil
}

func newGoalUI(t *testing.T, ws *goalWorkspace, files []SessionFile) *UI {
	t.Helper()
	u := newFrameTestUI(t)
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess", Title: "Demo"}
	u.sessionGoal = u.loadSessionGoal("sess")
	u.sessionFiles = files
	u.mouseHover = true
	u.focus = uiFocusSidebar
	u.updateLayoutAndSize()
	_ = u.View()
	return u
}

func goalArea(t *testing.T, u *UI) sidebarGoalArea {
	t.Helper()
	require.Len(t, u.sidebarGoalAreas, 1)
	return u.sidebarGoalAreas[0]
}

func TestSidebarGoalRendersStatesAndUpdates(t *testing.T) {
	t.Parallel()

	goal := workspace.Goal{
		ID:            "goal-1",
		Revision:      2,
		Objective:     "Ship P2 goals and queue",
		Phase:         workspace.GoalPhaseActive,
		Activation:    workspace.GoalActivationArmed,
		MaxGoalRounds: 9,
		RoundsStarted: 1,
	}
	ws := newGoalWorkspace(goal)
	u := newGoalUI(t, ws, []SessionFile{{Path: "/tmp/crush-test/a.go"}})
	rendered := ansi.Strip(u.sidebarContent)
	require.Contains(t, rendered, "Goal")
	require.Contains(t, rendered, "Ship P2 goals and queue")
	require.Contains(t, rendered, "active")
	require.Contains(t, rendered, "armed")
	require.Contains(t, rendered, "1/9")
	require.Len(t, u.sidebarGoalAreas, 1)
	require.Len(t, u.sidebarGoalRows, 1)

	// Blocked/paused state carries state, activation, rounds, and reason.
	blocked := goal
	blocked.Phase = workspace.GoalPhaseBlocked
	blocked.Activation = workspace.GoalActivationDisarmed
	blocked.RoundsStarted = 2
	blocked.BlockedReason = &workspace.GoalBlockedReason{Code: "needs-input", Message: "Waiting on user"}
	ws.setGoal("sess", &blocked)
	u.Update(workspace.GoalsUpdate{SessionID: "sess"})
	_ = u.View()
	rendered = ansi.Strip(u.sidebarContent)
	require.Contains(t, rendered, "blocked")
	require.Contains(t, rendered, "disarmed")
	require.Contains(t, rendered, "2/9")
	require.Contains(t, rendered, "needs-input")
	wide := ansi.Strip(u.goalInfo(60))
	require.Contains(t, wide, "Waiting on user")
	require.NotContains(t, rendered, "Ship P2 goals and queue\n  active")

	// An update for another session does not clobber the current goal.
	ws.setGoal("other", &workspace.Goal{ID: "goal-other", Objective: "Other", Phase: workspace.GoalPhaseActive})
	u.Update(workspace.GoalsUpdate{SessionID: "other"})
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, "goal-1", u.sessionGoal.ID)

	// Completed state renders cleanly too.
	complete := blocked
	complete.Phase = workspace.GoalPhaseComplete
	complete.BlockedReason = nil
	ws.setGoal("sess", &complete)
	u.Update(workspace.GoalsUpdate{SessionID: "sess"})
	_ = u.View()
	require.Contains(t, ansi.Strip(u.sidebarContent), "complete")

	// Narrow widths truncate without overflow and keep the heading.
	for _, width := range []int{12, 18, 24, 30} {
		section := u.goalInfo(width)
		require.NotEmpty(t, section)
		for _, line := range strings.Split(ansi.Strip(section), "\n") {
			require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), width,
				"width %d overflowed: %q", width, line)
		}
		require.Contains(t, ansi.Strip(section), "Goal")
	}
}

func TestSidebarGoalHiddenWhenAbsentOrUnavailable(t *testing.T) {
	t.Parallel()

	// A GoalHost with no current goal renders no section.
	u := newGoalUI(t, newGoalWorkspace(), []SessionFile{{Path: "/tmp/crush-test/a.go"}})
	require.Nil(t, u.sessionGoal)
	require.Contains(t, ansi.Strip(u.sidebarContent), "Modified Files")
	require.Empty(t, u.goalInfo(30))
	require.Empty(t, u.sidebarGoalRows)
	require.Empty(t, u.sidebarGoalAreas)
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Goal")

	// A workspace without GoalHost yields no goal and no error.
	plain := newFrameTestUI(t)
	plain.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	plain.session = &session.Session{ID: "sess"}
	require.Nil(t, plain.loadSessionGoal("sess"))
	plain.updateLayoutAndSize()
	_ = plain.View()
	require.Empty(t, plain.goalInfo(30))
	require.NotContains(t, ansi.Strip(plain.sidebarContent), "Goal")

	// An unavailable sideband goals feature hides an otherwise cached goal.
	ws := newGoalWorkspace(workspace.Goal{ID: "goal-1", Objective: "Ship goals", Phase: workspace.GoalPhaseActive})
	ws.setAvailable(false)
	u = newGoalUI(t, ws, nil)
	require.Nil(t, u.sessionGoal)
	require.Empty(t, u.goalInfo(30))
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Goal")
	require.Contains(t, u.View().Content, "Modified Files")

	// Clearing the goal removes the section after an update.
	ws.setAvailable(true)
	ws.setGoal("sess", &workspace.Goal{ID: "goal-1", Objective: "Ship goals", Phase: workspace.GoalPhaseActive})
	u.sessionGoal = u.loadSessionGoal("sess")
	_ = u.View()
	require.Contains(t, ansi.Strip(u.sidebarContent), "Ship goals")
	ws.setGoal("sess", nil)
	u.Update(workspace.GoalsUpdate{SessionID: "sess"})
	_ = u.View()
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Ship goals")
	require.Empty(t, u.goalInfo(30))

	// Starting a new session clears the cached goal row.
	ws.setGoal("sess", &workspace.Goal{ID: "goal-1", Objective: "Ship goals", Phase: workspace.GoalPhaseActive})
	u.sessionGoal = u.loadSessionGoal("sess")
	_ = u.View()
	u.newSession()
	require.Nil(t, u.sessionGoal)
}

func TestSidebarGoalMouseGeometryHoverAndClick(t *testing.T) {
	t.Parallel()

	goal := workspace.Goal{
		ID:            "goal-1",
		Revision:      1,
		Objective:     "Ship P2 goals and queue",
		Phase:         workspace.GoalPhaseActive,
		Activation:    workspace.GoalActivationArmed,
		MaxGoalRounds: 5,
		RoundsStarted: 1,
	}
	files := []SessionFile{
		{Path: "/tmp/crush-test/a.go", Additions: 1},
		{Path: "/tmp/crush-test/b.go", Deletions: 1},
	}
	ws := newGoalWorkspace(goal)
	u := newGoalUI(t, ws, files)
	_ = u.View()
	require.NotEmpty(t, u.sidebarGoalAreas)
	require.NotEmpty(t, u.sidebarFileRows)

	// Adding the Goal section pushes files down without breaking row math.
	lines := strings.Split(u.sidebarContent, "\n")
	require.Contains(t, lines[u.sidebarFileRows[0]], "a.go")
	hidden := newGoalUI(t, newGoalWorkspace(), files)
	require.Less(t, hidden.sidebarFileRows[0], u.sidebarFileRows[0])

	// Hovering the goal row highlights only that row and changes styling
	// without changing layout or height.
	before := u.View()
	area := goalArea(t, u)
	pt := image.Pt(area.rect.Min.X+2, area.rect.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: pt.X, Y: pt.Y}))
	require.True(t, u.sidebarHoverGoal)
	require.Zero(t, u.sidebarHoverFile)
	require.Zero(t, u.sidebarHoverJob)
	require.Zero(t, u.sidebarHoverSubagent)
	require.Equal(t, "sidebar-goal", u.router().Hovered())
	hovered := u.View()
	require.NotEqual(t, before.Content, hovered.Content, "hover must repaint the goal row")
	require.Equal(t, strings.Count(before.Content, "\n"), strings.Count(hovered.Content, "\n"),
		"hover must not change layout height")
	require.Equal(t, trimANSI(before.Content), trimANSI(hovered.Content),
		"hover must change styling only")
	require.True(t, u.sidebarGoalAt(area.rect.Min.X+1, area.rect.Min.Y))

	// File hover still wins and clears the goal highlight.
	fileLine := u.sidebarFileRows[0] - u.sidebarOffset
	filePt := image.Pt(u.sidebarContentRect.Min.X+1, u.sidebarContentRect.Min.Y+fileLine)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: filePt.X, Y: filePt.Y}))
	require.Equal(t, 1, u.sidebarHoverFile)
	require.False(t, u.sidebarHoverGoal)
	require.Equal(t, "sidebar-file-0", u.router().Hovered())

	// Clicking the goal row opens the native Goal dialog without moving
	// keyboard focus.
	focus := u.focus
	u.focus = uiFocusEditor
	area = goalArea(t, u)
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{
		X: area.rect.Min.X + 2, Y: area.rect.Min.Y, Button: tea.MouseLeft,
	}))
	require.Nil(t, cmd)
	require.True(t, u.dialog.ContainsDialog(dialog.GoalID))
	require.Equal(t, uiFocusEditor, u.focus, "opening the goal dialog must not move keyboard focus")
	require.False(t, u.sidebarHoverGoal, "click clears the hover highlight")
	u.focus = focus

	// Enter on a focused sidebar opens the goal when no job is present.
	u.dialog.CloseDialog(dialog.GoalID)
	u.focus = uiFocusSidebar
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.GoalID))
}

func TestSidebarGoalGeometryClippedWhenScrolled(t *testing.T) {
	t.Parallel()

	ws := newGoalWorkspace(workspace.Goal{
		ID:         "goal-1",
		Objective:  "Ship P2 goals and queue",
		Phase:      workspace.GoalPhaseActive,
		Activation: workspace.GoalActivationArmed,
	})
	u := newGoalUI(t, ws, sidebarAgentFiles(40))
	require.NotEmpty(t, u.sidebarGoalAreas)
	u.sidebarOffset = 1
	_ = u.View()
	for _, area := range u.sidebarGoalAreas {
		require.True(t, area.rect.In(u.sidebarContentRect))
		require.Positive(t, area.rect.Dy())
		require.True(t, u.sidebarGoalAt(area.rect.Min.X+1, area.rect.Min.Y))
	}
}

func runGoalDialogAction(t *testing.T, u *UI, msg tea.Msg) []tea.Msg {
	t.Helper()
	cmd := u.handleDialogMsg(msg)
	require.NotNil(t, cmd, "dialog action must produce a command")
	msgs := collectLeafMsgs(cmd)
	require.Len(t, msgs, 1)
	_, ok := msgs[0].(goalControlMsg)
	require.True(t, ok, "expected goalControlMsg, got %T", msgs[0])
	return msgs
}

func TestGoalModelCreateEditPauseResumeCompleteClearCallsHost(t *testing.T) {
	t.Parallel()

	ws := newGoalWorkspace()
	u := newGoalUI(t, ws, nil)
	require.Nil(t, u.sessionGoal)

	// Create through the dialog: paste objective, submit.
	require.Nil(t, u.openGoalDialog())
	require.True(t, u.dialog.ContainsDialog(dialog.GoalID))
	u.handleDialogMsg(tea.PasteMsg{Content: "Ship P2 goals"})
	msgs := runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, u.dialog.ContainsDialog(dialog.GoalID), "submitting closes the Goal dialog")
	_, follow := u.Update(msgs[0])
	notice, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, notice.Type)
	require.Contains(t, notice.Msg, "Goal created")
	ws.mu.Lock()
	require.Len(t, ws.controlCalls, 1)
	require.Equal(t, workspace.GoalActionCreate, ws.controlCalls[0].action)
	require.Equal(t, "sess", ws.controlCalls[0].sessionID)
	require.NotNil(t, ws.controlCalls[0].params.Objective)
	require.Equal(t, "Ship P2 goals", *ws.controlCalls[0].params.Objective)
	ws.mu.Unlock()
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, "Ship P2 goals", u.sessionGoal.Objective)
	_ = u.View()
	require.Contains(t, ansi.Strip(u.sidebarContent), "Ship P2 goals")

	// Pause: the active goal lists Pause after Edit.
	pauseRef := u.sessionGoal.GoalRef()
	require.Nil(t, u.openGoalDialog())
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	msgs = runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	_, follow = u.Update(msgs[0])
	notice, _ = firstInfoMsg(collectLeafMsgs(follow))
	require.Contains(t, notice.Msg, "Goal paused")
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, workspace.GoalPhasePaused, u.sessionGoal.Phase)
	ws.mu.Lock()
	require.Equal(t, workspace.GoalActionPause, ws.controlCalls[1].action)
	require.Equal(t, pauseRef, ws.controlCalls[1].params.Ref)
	ws.mu.Unlock()

	// Resume: the paused goal lists Resume after Edit.
	require.Nil(t, u.openGoalDialog())
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	msgs = runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = u.Update(msgs[0])
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, workspace.GoalPhaseActive, u.sessionGoal.Phase)
	ws.mu.Lock()
	require.Equal(t, workspace.GoalActionResume, ws.controlCalls[2].action)
	ws.mu.Unlock()

	// Edit: Enter on the selected Edit action switches to the prefilled form;
	// appending text and submitting sends an edit with the snapshot ref.
	require.Nil(t, u.openGoalDialog())
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	u.handleDialogMsg(tea.PasteMsg{Content: " and queue"})
	msgs = runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = u.Update(msgs[0])
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, "Ship P2 goals and queue", u.sessionGoal.Objective)
	ws.mu.Lock()
	require.Equal(t, workspace.GoalActionEdit, ws.controlCalls[3].action)
	require.NotNil(t, ws.controlCalls[3].params.Objective)
	require.Equal(t, "Ship P2 goals and queue", *ws.controlCalls[3].params.Objective)
	require.Equal(t, "goal-1", ws.controlCalls[3].params.Ref.ID)
	ws.mu.Unlock()

	// Complete: Edit, Pause, Complete, Clear; Complete is index 2.
	require.Nil(t, u.openGoalDialog())
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	msgs = runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	_, _ = u.Update(msgs[0])
	require.NotNil(t, u.sessionGoal)
	require.Equal(t, workspace.GoalPhaseComplete, u.sessionGoal.Phase)
	ws.mu.Lock()
	require.Equal(t, workspace.GoalActionComplete, ws.controlCalls[4].action)
	ws.mu.Unlock()

	// Clear: a completed goal lists Edit then Clear; confirming with y sends
	// clear and removes the goal and sidebar section.
	clearRef := u.sessionGoal.GoalRef()
	require.Nil(t, u.openGoalDialog())
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Nil(t, u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	msgs = runGoalDialogAction(t, u, tea.KeyPressMsg{Code: 'y', Text: "y"})
	_, _ = u.Update(msgs[0])
	require.Nil(t, u.sessionGoal)
	ws.mu.Lock()
	require.Equal(t, workspace.GoalActionClear, ws.controlCalls[5].action)
	require.Equal(t, clearRef, ws.controlCalls[5].params.Ref)
	ws.mu.Unlock()
	_ = u.View()
	require.NotContains(t, ansi.Strip(u.sidebarContent), "Ship P2 goals")
}

func TestGoalModelControlErrorWarnsWithoutDroppingGoal(t *testing.T) {
	t.Parallel()

	goal := workspace.Goal{
		ID:         "goal-1",
		Revision:   2,
		Objective:  "Ship P2 goals",
		Phase:      workspace.GoalPhaseActive,
		Activation: workspace.GoalActivationArmed,
	}
	ws := newGoalWorkspace(goal)
	u := newGoalUI(t, ws, nil)
	require.NotNil(t, u.sessionGoal)

	ws.mu.Lock()
	ws.controlErr = errors.New("GOAL_STALE_REVISION: ref is stale")
	ws.mu.Unlock()
	require.Nil(t, u.openGoalDialog())
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	msgs := runGoalDialogAction(t, u, tea.KeyPressMsg{Code: tea.KeyEnter})
	_, follow := u.Update(msgs[0])
	warning, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, warning.Type)
	require.Contains(t, warning.Msg, "Could not pause goal")
	require.Contains(t, warning.Msg, "GOAL_STALE_REVISION")
	require.NotNil(t, u.sessionGoal, "a failed control keeps the cached goal visible")
	require.Equal(t, goal.Objective, u.sessionGoal.Objective)

	// Opening the dialog without an available GoalHost warns instead.
	ws.setAvailable(false)
	cmd := u.openGoalDialog()
	require.NotNil(t, cmd)
	info, ok := firstInfoMsg(collectLeafMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Goals are not available")
}
