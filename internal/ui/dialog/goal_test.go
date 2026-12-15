package dialog

import (
	"context"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

func TestGoalDialogCreateValidationAndMaxRounds(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewGoal(com, "sess", nil)
	require.Equal(t, GoalID, d.ID())
	require.False(t, d.HandlesHover(), "the create form has no hoverable rows")

	rendered := dialogText(d)
	require.Contains(t, rendered, "New Goal")
	require.Contains(t, rendered, "Goal objective")
	require.Contains(t, rendered, "Max rounds")

	// Enter on an empty objective stays in the form with an inline error.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Contains(t, dialogText(d), "Goal objective cannot be empty.")

	// Typing an objective and submitting creates the goal without rounds.
	d.HandleMsg(tea.PasteMsg{Content: "Ship P2 goals"})
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	create, ok := action.(ActionGoalControl)
	require.True(t, ok, "enter must submit create, got %T", action)
	require.Equal(t, ActionGoalControl{
		SessionID: "sess",
		Action:    workspace.GoalActionCreate,
		Objective: "Ship P2 goals",
	}, create)

	// Tab focuses max rounds, which is validated and mapped when valid.
	d = NewGoal(com, "sess", nil)
	d.HandleMsg(tea.PasteMsg{Content: "Ship P2 goals"})
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyTab}))
	require.Equal(t, 1, d.focus)
	d.HandleMsg(tea.PasteMsg{Content: "abc"})
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Contains(t, dialogText(d), "positive integer")

	d = NewGoal(com, "sess", nil)
	d.HandleMsg(tea.PasteMsg{Content: "Ship P2 goals"})
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyTab})
	d.HandleMsg(tea.PasteMsg{Content: "9"})
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	create, ok = action.(ActionGoalControl)
	require.True(t, ok)
	require.Equal(t, workspace.GoalActionCreate, create.Action)
	require.NotNil(t, create.MaxGoalRounds)
	require.Equal(t, 9, *create.MaxGoalRounds)
}

func TestGoalDialogViewActionsAndRefs(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	active := &workspace.Goal{
		ID:            "goal-1",
		Revision:      3,
		Objective:     "Ship P2 goals and queue",
		Phase:         workspace.GoalPhaseActive,
		Activation:    workspace.GoalActivationArmed,
		MaxGoalRounds: 5,
		RoundsStarted: 1,
		BlockedReason: &workspace.GoalBlockedReason{Code: "needs-input", Message: "Waiting on user"},
	}
	d := NewGoal(com, "sess", active)
	require.True(t, d.HandlesHover())
	rendered := dialogText(d)
	require.Contains(t, rendered, "Goal")
	require.Contains(t, rendered, "Ship P2 goals and queue")
	require.Contains(t, rendered, "active")
	require.Contains(t, rendered, "armed")
	require.Contains(t, rendered, "1/5")
	require.Contains(t, rendered, "Waiting on user")
	require.Contains(t, rendered, "Edit objective")
	require.Contains(t, rendered, "Pause goal")
	require.Contains(t, rendered, "Complete goal")
	require.Contains(t, rendered, "Clear goal")
	require.NotContains(t, rendered, "Resume goal")

	// Pause captures the current GoalRef.
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	pause, ok := action.(ActionGoalControl)
	require.True(t, ok, "enter on Pause must return a control action, got %T", action)
	require.Equal(t, workspace.GoalActionPause, pause.Action)
	require.Equal(t, workspace.GoalRef{ID: "goal-1", Revision: 3}, pause.Ref)

	// Complete is the second control after Pause.
	d = NewGoal(com, "sess", active)
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	complete, ok := action.(ActionGoalControl)
	require.True(t, ok)
	require.Equal(t, workspace.GoalActionComplete, complete.Action)
	require.Equal(t, workspace.GoalRef{ID: "goal-1", Revision: 3}, complete.Ref)

	// A paused goal offers Resume instead of Pause.
	paused := *active
	paused.Phase = workspace.GoalPhasePaused
	d = NewGoal(com, "sess", &paused)
	rendered = dialogText(d)
	require.Contains(t, rendered, "Resume goal")
	require.NotContains(t, rendered, "Pause goal")
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	resume, ok := action.(ActionGoalControl)
	require.True(t, ok)
	require.Equal(t, workspace.GoalActionResume, resume.Action)
	require.Equal(t, workspace.GoalRef{ID: "goal-1", Revision: 3}, resume.Ref)

	// A complete goal only offers edit and clear.
	completeGoal := *active
	completeGoal.Phase = workspace.GoalPhaseComplete
	d = NewGoal(com, "sess", &completeGoal)
	require.Len(t, d.actions.Items(), 2)
	rendered = dialogText(d)
	require.Contains(t, rendered, "Edit objective")
	require.Contains(t, rendered, "Clear goal")
	require.NotContains(t, rendered, "Complete goal")
}

func TestGoalDialogEditPrefillAndCancel(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	goal := &workspace.Goal{
		ID:            "goal-1",
		Revision:      2,
		Objective:     "Old objective",
		Phase:         workspace.GoalPhaseActive,
		Activation:    workspace.GoalActivationArmed,
		MaxGoalRounds: 7,
		RoundsStarted: 2,
	}
	d := NewGoal(com, "sess", goal)
	// Enter on the selected first action ("Edit objective") switches to the
	// prefilled form without dispatching a control action.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Equal(t, goalModeForm, d.mode)
	rendered := dialogText(d)
	require.Contains(t, rendered, "Edit Goal")
	require.Contains(t, rendered, "Old objective")
	require.Contains(t, rendered, "7")

	// Escape cancels edit back to the action view, not close the dialog.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEsc}))
	require.Equal(t, goalModeView, d.mode)

	// Edit again, append text, and submit; the original ref is preserved.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	d.HandleMsg(tea.PasteMsg{Content: ", edited"})
	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	edit, ok := action.(ActionGoalControl)
	require.True(t, ok, "edit submit must return a control action, got %T", action)
	require.Equal(t, workspace.GoalActionEdit, edit.Action)
	require.Equal(t, "Old objective, edited", edit.Objective)
	require.NotNil(t, edit.MaxGoalRounds)
	require.Equal(t, 7, *edit.MaxGoalRounds)
	require.Equal(t, workspace.GoalRef{ID: "goal-1", Revision: 2}, edit.Ref)
}

func TestGoalDialogClearRequiresConfirmation(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	goal := &workspace.Goal{
		ID:         "goal-1",
		Revision:   4,
		Objective:  "Ship P2 goals",
		Phase:      workspace.GoalPhaseActive,
		Activation: workspace.GoalActivationArmed,
	}
	// Select Clear (Edit, Pause, Complete, Clear).
	openClear := func(t *testing.T) *Goal {
		t.Helper()
		d := NewGoal(com, "sess", goal)
		for range 3 {
			d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
		require.Equal(t, goalModeConfirmClear, d.mode)
		return d
	}

	d := openClear(t)
	rendered := dialogText(d)
	require.Contains(t, rendered, "Clear Goal?")
	require.Contains(t, rendered, "Clear")
	require.Contains(t, rendered, "Cancel")

	// Cancel is the default. Enter cancels back to the action list.
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
	require.Equal(t, goalModeView, d.mode)

	// y confirms clear with the snapshot ref.
	d = openClear(t)
	action := d.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})
	clear, ok := action.(ActionGoalControl)
	require.True(t, ok, "y must clear, got %T", action)
	require.Equal(t, workspace.GoalActionClear, clear.Action)
	require.Equal(t, workspace.GoalRef{ID: "goal-1", Revision: 4}, clear.Ref)

	// Left switches to Clear and Enter confirms; n cancels.
	d = openClear(t)
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyLeft}))
	action = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	clear, ok = action.(ActionGoalControl)
	require.True(t, ok)
	require.Equal(t, workspace.GoalActionClear, clear.Action)
	d = openClear(t)
	require.Nil(t, d.HandleMsg(tea.KeyPressMsg{Code: 'n', Text: "n"}))
	require.Equal(t, goalModeView, d.mode)

	// Clicking the Clear button confirms through the same compositor.
	d = openClear(t)
	drawHoverDialog(d)
	clearX, clearY := goalDialogButtonPoint(t, d, 0)
	action = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: clearX, Y: clearY, Button: tea.MouseLeft}))
	clear, ok = action.(ActionGoalControl)
	require.True(t, ok)
	require.Equal(t, workspace.GoalActionClear, clear.Action)
}

func TestGoalDialogMouseActionsAndHover(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	goal := &workspace.Goal{
		ID:         "goal-1",
		Revision:   1,
		Objective:  "Ship P2 goals",
		Phase:      workspace.GoalPhaseActive,
		Activation: workspace.GoalActivationArmed,
	}
	d := NewGoal(com, "sess", goal)
	drawHoverDialog(d)
	assertRowHover(t, d, d.actions.List, d.listArea, d.HandleMsg)

	// Clicking a non-edit action activates it like Enter.
	point := listRowPoint(t, d.actions.List, d.listArea, 1)
	action := clickAt(d, point.X, point.Y)
	pause, ok := action.(ActionGoalControl)
	require.True(t, ok, "click on Pause must return its action, got %T", action)
	require.Equal(t, workspace.GoalActionPause, pause.Action)
	require.Equal(t, 1, d.actions.Selected())

	// Clicking Edit switches to the form instead of returning an action.
	d = NewGoal(com, "sess", goal)
	drawHoverDialog(d)
	point = listRowPoint(t, d.actions.List, d.listArea, 0)
	require.Nil(t, clickAt(d, point.X, point.Y))
	require.Equal(t, goalModeForm, d.mode)

	// A backdrop click closes the view dialog.
	d = NewGoal(com, "sess", goal)
	drawHoverDialog(d)
	action = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft}))
	_, ok = action.(ActionClose)
	require.True(t, ok, "backdrop click must close, got %T", action)

	// Narrow draw stays inside its area without panicking.
	scr := uv.NewScreenBuffer(30, 18)
	d.Draw(scr, image.Rect(0, 0, 30, 18))
	require.NotEmpty(t, screenText(scr))
}

func goalDialogButtonPoint(t *testing.T, d *Goal, index int) (int, int) {
	t.Helper()
	require.NotNil(t, d.compositor, "expected confirm buttons to be drawn")
	for y := 0; y < 40; y++ {
		for x := 0; x < 100; x++ {
			if common.HitButtonIndex(d.compositor, x, y) == index {
				return x, y
			}
		}
	}
	require.FailNowf(t, "button not found", "index=%d", index)
	return 0, 0
}

// goalPaletteWorkspace combines agent commands, goal availability, and the
// nativized-command declaration for palette tests.
type goalPaletteWorkspace struct {
	agentPaletteWorkspace
	nativized      []string
	goalsAvailable bool
}

func (w *goalPaletteWorkspace) NativizedCommands() []string { return w.nativized }

func (w *goalPaletteWorkspace) GoalsAvailable() bool { return w.goalsAvailable }

func (w *goalPaletteWorkspace) Goals(string) (workspace.Goal, bool) {
	return workspace.Goal{}, false
}

func (w *goalPaletteWorkspace) ControlGoal(context.Context, string, workspace.GoalAction, workspace.GoalControlParams) (workspace.Goal, error) {
	return workspace.Goal{}, nil
}

func TestCommandsPaletteGoalEntryAndNativizedSlashHiding(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	makeWorkspace := func(nativized []string, available bool) *goalPaletteWorkspace {
		ws := &goalPaletteWorkspace{
			agentPaletteWorkspace: agentPaletteWorkspace{
				cfg: &config.Config{},
				commands: []workspace.AgentCommand{
					{Name: "goal", Description: "Set or view the goal for a long-running task"},
					{Name: "compact", Description: "Compact older conversation history"},
				},
			},
			nativized:      nativized,
			goalsAvailable: available,
		}
		return ws
	}

	ws := makeWorkspace([]string{"goal"}, true)
	c, err := NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "sess", true, false, false, false, nil)
	require.NoError(t, err)
	require.Contains(t, commandTitles(c), "Goal…")
	for _, item := range agentPaletteItems(t, c) {
		require.NotEqual(t, "/goal", item.title, "the native Goal entry hides /goal")
	}
	agentTitles := make([]string, 0)
	for _, item := range agentPaletteItems(t, c) {
		agentTitles = append(agentTitles, item.title)
	}
	require.Equal(t, []string{"/compact"}, agentTitles)

	// Without the nativized declaration the slash row stays visible.
	ws = makeWorkspace(nil, true)
	c, err = NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "sess", true, false, false, false, nil)
	require.NoError(t, err)
	require.Contains(t, commandTitles(c), "Goal…")
	agentTitles = agentTitles[:0]
	for _, item := range agentPaletteItems(t, c) {
		agentTitles = append(agentTitles, item.title)
	}
	require.Equal(t, []string{"/goal", "/compact"}, agentTitles)

	// When goals are unavailable the native entry is hidden and /goal stays.
	ws = makeWorkspace(nil, false)
	c, err = NewCommands(&common.Common{Workspace: ws, Styles: &sty}, "sess", true, false, false, false, nil)
	require.NoError(t, err)
	require.NotContains(t, strings.Join(commandTitles(c), "\n"), "Goal…")
	agentTitles = agentTitles[:0]
	for _, item := range agentPaletteItems(t, c) {
		agentTitles = append(agentTitles, item.title)
	}
	require.Equal(t, []string{"/goal", "/compact"}, agentTitles)
}
