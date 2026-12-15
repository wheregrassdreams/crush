package model

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

const goalControlTimeout = 10 * time.Second

// goalControlMsg carries the outcome of a goals.control call back into the
// UI update loop.
type goalControlMsg struct {
	sessionID string
	action    workspace.GoalAction
	goal      workspace.Goal
	err       error
}

// openGoalDialog opens the native Goal dialog for the current session,
// preselecting the cached goal when one exists.
func (m *UI) openGoalDialog() tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("No active session for goals.")
	}
	if !workspace.GoalHostAvailable(m.com.Workspace) {
		return util.ReportWarn("Goals are not available for this session.")
	}
	host := m.com.Workspace.(workspace.GoalHost)
	if m.dialog.ContainsDialog(dialog.GoalID) {
		m.dialog.BringToFront(dialog.GoalID)
		return nil
	}
	var current *workspace.Goal
	if goal, ok := host.Goals(m.session.ID); ok {
		current = &goal
	}
	m.sessionGoal = current
	m.dialog.OpenDialog(dialog.NewGoal(m.com, m.session.ID, current))
	return nil
}

// controlGoal returns the command that performs a Goal dialog action through
// the optional GoalHost off the Update goroutine.
func (m *UI) controlGoal(msg dialog.ActionGoalControl) tea.Cmd {
	sessionID := msg.SessionID
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	action := msg.Action
	params := workspace.GoalControlParams{
		MaxGoalRounds: msg.MaxGoalRounds,
		Ref:           msg.Ref,
		Reason:        msg.Reason,
	}
	if action == workspace.GoalActionCreate || action == workspace.GoalActionEdit {
		objective := msg.Objective
		params.Objective = &objective
	}
	ws := m.com.Workspace
	return func() tea.Msg {
		if !workspace.GoalHostAvailable(ws) {
			return goalControlMsg{
				sessionID: sessionID,
				action:    action,
				err:       errors.New("goals are not available"),
			}
		}
		host := ws.(workspace.GoalHost)
		ctx, cancel := context.WithTimeout(context.Background(), goalControlTimeout)
		defer cancel()
		goal, err := host.ControlGoal(ctx, sessionID, action, params)
		return goalControlMsg{
			sessionID: sessionID,
			action:    action,
			goal:      goal,
			err:       err,
		}
	}
}

// handleGoalControl reports the result of a goal control action and refreshes
// the sidebar goal from the workspace cache.
func (m *UI) handleGoalControl(msg goalControlMsg) tea.Cmd {
	if msg.err != nil {
		return util.ReportWarn("Could not " + goalActionVerb(msg.action) + " goal: " + util.FormatError(msg.err))
	}
	if m.session != nil && m.session.ID == msg.sessionID {
		m.sessionGoal = m.loadSessionGoal(msg.sessionID)
	}
	return util.ReportInfo(goalActionNotice(msg.action))
}

func goalActionVerb(action workspace.GoalAction) string {
	switch action {
	case workspace.GoalActionCreate:
		return "create"
	case workspace.GoalActionEdit:
		return "update"
	case workspace.GoalActionPause:
		return "pause"
	case workspace.GoalActionResume:
		return "resume"
	case workspace.GoalActionComplete:
		return "complete"
	case workspace.GoalActionBlock:
		return "block"
	case workspace.GoalActionClear:
		return "clear"
	case workspace.GoalActionDisarm:
		return "disarm"
	default:
		return "control"
	}
}

func goalActionNotice(action workspace.GoalAction) string {
	switch action {
	case workspace.GoalActionCreate:
		return "Goal created."
	case workspace.GoalActionEdit:
		return "Goal updated."
	case workspace.GoalActionPause:
		return "Goal paused."
	case workspace.GoalActionResume:
		return "Goal resumed."
	case workspace.GoalActionComplete:
		return "Goal completed."
	case workspace.GoalActionBlock:
		return "Goal blocked."
	case workspace.GoalActionClear:
		return "Goal cleared."
	case workspace.GoalActionDisarm:
		return "Goal disarmed."
	default:
		return "Goal updated."
	}
}
