package model

import (
	"context"
	"errors"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

type nativePlanWorkspace struct {
	sidebandCommandWorkspace
	planAvailable bool
	planStates    map[string]workspace.PlanModeState
	planSetCalls  []bool
	planSetIDs    []string
	planSetErr    error
}

func (w *nativePlanWorkspace) PlanModeAvailable() bool { return w.planAvailable }

func (w *nativePlanWorkspace) PlanModeState(sessionID string) (workspace.PlanModeState, bool) {
	state, ok := w.planStates[sessionID]
	return state, ok
}

func (w *nativePlanWorkspace) SetPlanMode(_ context.Context, sessionID string, active bool) (workspace.PlanModeState, error) {
	w.planSetCalls = append(w.planSetCalls, active)
	w.planSetIDs = append(w.planSetIDs, sessionID)
	if w.planSetErr != nil {
		return workspace.PlanModeState{}, w.planSetErr
	}
	state := workspace.PlanModeState{Active: active}
	if w.planStates == nil {
		w.planStates = make(map[string]workspace.PlanModeState)
	}
	w.planStates[sessionID] = state
	return state, nil
}

func dshPlanAgentCommand() workspace.AgentCommand {
	return workspace.AgentCommand{
		Name:         "plan",
		Description:  "Enter or leave plan mode",
		Hint:         "[off|message]",
		DefinitionID: "@deepseek-ai/dsh-plan-mode",
		Source:       "@deepseek-ai/dsh-plan-mode",
	}
}

func newNativePlanUI(t *testing.T, available bool) (*UI, *nativePlanWorkspace) {
	t.Helper()
	ws := &nativePlanWorkspace{
		sidebandCommandWorkspace: sidebandCommandWorkspace{
			testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		},
		planAvailable: available,
		planStates:    make(map[string]workspace.PlanModeState),
	}
	u := newSidebandCommandUI(ws)
	u.session = sessionForTest("s1")
	return u, ws
}

func runUICommand(u *UI, cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	var out []tea.Msg
	var feed func(tea.Cmd)
	feed = func(c tea.Cmd) {
		for _, leaf := range batchLeaves(c) {
			msg := leaf()
			if msg == nil {
				continue
			}
			out = append(out, msg)
			if _, isInfo := msg.(util.InfoMsg); isInfo {
				_, next := u.Update(msg)
				feed(next)
				continue
			}
			switch msg.(type) {
			case nativePlanSwitchedMsg, modeSwitchedMsg, sidebandCommandResultMsg, permissionPresetSetMsg:
				_, next := u.Update(msg)
				feed(next)
			}
		}
	}
	feed(cmd)
	return out
}

func TestNativePlanShiftTabEntersAndLeavesThroughSideband(t *testing.T) {
	u, ws := newNativePlanUI(t, true)

	msgs := runUICommand(u, u.toggleInputMode())
	require.Equal(t, []bool{true}, ws.planSetCalls)
	require.Equal(t, []string{"s1"}, ws.planSetIDs)
	require.Equal(t, uiInputModePlan, u.mode)
	require.False(t, u.modeSwitching)
	require.Empty(t, ws.setMainCalledWith, "native plan entry must not switch ACP agents")
	require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypePlan, Msg: planModeBannerMsg})
	u.status.SetMode(u.mode, u.permModeCached())
	require.Contains(t, ansiStrip(u.status.modeBadge()), "PLAN")

	// Next Shift+Tab leaves DSH plan mode and lands on the YOLO coding rung.
	msgs = runUICommand(u, u.toggleInputMode())
	require.Equal(t, []bool{true, false}, ws.planSetCalls)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, permission.PermissionModeYolo, ws.permMode)
	require.Equal(t, permission.PermissionModeYolo, u.permModeCached())
	require.Contains(t, msgs, util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})
	require.Empty(t, ws.runPrompts)

	// Third Shift+Tab drops YOLO back to code without a plan RPC.
	_ = runUICommand(u, u.toggleInputMode())
	require.Equal(t, []bool{true, false}, ws.planSetCalls)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, permission.PermissionModeNormal, ws.permMode)
}

func TestNativePlanUpdateNotificationsDriveModeBadge(t *testing.T) {
	u, ws := newNativePlanUI(t, true)

	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: true},
	})
	require.Equal(t, uiInputModePlan, u.mode)
	require.True(t, u.nativePlanKnown)
	require.True(t, u.nativePlanState.Active)

	// pending exit (active still true, target false) shows the target code.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: true, Pending: true},
	})
	require.Equal(t, uiInputModeCode, u.mode)

	// pending enter (active false, target true) shows plan.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: false, Pending: true},
	})
	require.Equal(t, uiInputModePlan, u.mode)

	// committed active state.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: true},
	})
	require.Equal(t, uiInputModePlan, u.mode)

	// Updates for another session never change the current badge.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "other",
		State:     workspace.PlanModeState{Active: false},
	})
	require.Equal(t, uiInputModePlan, u.mode)

	// Commit exit updates the badge back to code.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: false},
	})
	require.Equal(t, uiInputModeCode, u.mode)
	require.NotEqual(t, "plan", ws.setMainCalledWith)
}

func TestNativePlanFailureRollsBackBadgeAndPermission(t *testing.T) {
	u, ws := newNativePlanUI(t, true)
	ws.planSetCalls = nil
	ws.planSetIDs = nil
	ws.planSetErr = errors.New("planMode rejected")

	msgs := runUICommand(u, u.toggleInputMode())
	require.Equal(t, uiInputModeCode, u.mode, "failed entry must not leave a plan badge")
	require.Equal(t, permission.PermissionModeNormal, ws.permMode)
	require.Equal(t, permission.PermissionModeNormal, u.permModeCached())
	require.False(t, u.modeSwitching)
	require.Equal(t, []bool{true}, ws.planSetCalls)
	var warned bool
	for _, msg := range msgs {
		if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn &&
			info.Msg == "Could not enter plan mode: planMode rejected" {
			warned = true
		}
	}
	require.True(t, warned, "failure must report a warning: %#v", msgs)

	// Enter plan successfully, then fail the exit: mode and permission stay
	// on plan rather than claiming code/YOLO.
	ws.planSetErr = nil
	runUICommand(u, u.toggleInputMode())
	require.Equal(t, uiInputModePlan, u.mode)
	require.Equal(t, permission.PermissionModeNormal, ws.permMode)
	ws.planSetErr = errors.New("planMode exit rejected")
	msgs = runUICommand(u, u.toggleInputMode())
	require.Equal(t, uiInputModePlan, u.mode, "failed exit must keep plan badge")
	require.Equal(t, permission.PermissionModeNormal, ws.permMode, "failed exit must not switch to YOLO")
	require.False(t, u.modeSwitching)
	var exitWarned bool
	for _, msg := range msgs {
		if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn &&
			info.Msg == "Could not leave plan mode: planMode exit rejected" {
			exitWarned = true
		}
	}
	require.True(t, exitWarned)
}

func TestNativePlanBusyWarnsWithoutCallingPlanSet(t *testing.T) {
	u, ws := newNativePlanUI(t, true)
	u.agentBusyCache.set(true)

	msgs := runUICommand(u, u.toggleInputMode())
	require.Empty(t, ws.planSetCalls)
	require.Equal(t, uiInputModeCode, u.mode)
	require.Contains(t, msgs, util.InfoMsg{
		Type: util.InfoTypeWarn,
		Msg:  "Agent is busy, please wait before switching input mode...",
	})
}

func TestLocalPlanFallbackUnchangedWithoutPlanHost(t *testing.T) {
	u, ws := newPlanUI(t, "sess-1")
	u.mode = uiInputModeCode
	u.permModeCache.set(permission.PermissionModeNormal)

	applyModeSwitchMsg(u, u.toggleInputMode())
	require.Equal(t, uiInputModePlan, u.mode)
	require.Equal(t, config.AgentPlan, ws.setMainCalledWith)
	require.Equal(t, 1, ws.updateCalls)

	applyModeSwitchMsg(u, u.toggleInputMode())
	require.Equal(t, uiInputModeCode, u.mode)
	require.Equal(t, permission.PermissionModeYolo, ws.permMode)
	require.Equal(t, config.AgentCoder, ws.setMainCalledWith)
	require.Equal(t, 2, ws.updateCalls)
	require.False(t, u.nativePlanKnown)
}

func TestNativePlanSkipsLocalSentinelHandoff(t *testing.T) {
	u, _ := newNativePlanUI(t, true)
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s1",
		State:     workspace.PlanModeState{Active: true},
	})
	require.Equal(t, uiInputModePlan, u.mode)

	u.handlePlanHandoff(workspace.RunComplete{
		SessionID: "s1",
		Text:      "Here is the plan.\n<!-- CRUSH_PLAN_READY -->",
	})
	require.False(t, isPlanHandoffInline(u),
		"native DSH plan mode must not open the local CRUSH_PLAN_READY handoff")
}

func TestNativePlanSyncsOnSessionSwitchAndDisconnect(t *testing.T) {
	u, ws := newNativePlanUI(t, true)
	ws.planStates["s1"] = workspace.PlanModeState{Active: true}
	ws.planStates["s2"] = workspace.PlanModeState{Active: false}

	u.syncNativePlanStateForSession("s1")
	require.Equal(t, uiInputModePlan, u.mode)
	require.Equal(t, "s1", u.nativePlanSessionID)

	// Switching sessions drops the old session's UI badge without calling
	// plan.set for the session being left, then adopts the new state.
	u.session = sessionForTest("s2")
	u.syncNativePlanStateForSession("s2")
	require.Equal(t, uiInputModeCode, u.mode)
	require.Empty(t, ws.planSetCalls)

	// A reconnect notification re-applies plan state for the current session.
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s2",
		State:     workspace.PlanModeState{Active: true},
	})
	require.Equal(t, uiInputModePlan, u.mode)

	// Disconnection clears the native state and badge.
	ws.planAvailable = false
	_, _ = u.Update(workspace.PlanModeUpdate{
		SessionID: "s2",
		State:     workspace.PlanModeState{Active: false},
	})
	require.Equal(t, uiInputModeCode, u.mode)
	require.False(t, u.nativePlanKnown)
}

func TestNativePlanPaletteAndTypedSlashEscapeHatch(t *testing.T) {
	u, ws := newNativePlanUI(t, true)
	plan := dshPlanAgentCommand()
	ws.merged = []workspace.AgentCommand{plan}
	ws.sideband = []workspace.AgentCommand{plan}
	ws.executeRes = workspace.CommandResult{Matched: true, Kind: "success", Text: "Plan mode off."}

	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "Plan Mode")
	require.NotContains(t, rendered, "/plan",
		"the /plan agent row must be hidden while native plan mode is available")

	// Activating the native palette entry calls plan.set through the same
	// path as Shift+Tab.
	for _, r := range "plan" {
		u.handleDialogMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	cmds := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	runUICommand(u, cmds)
	require.Equal(t, []bool{true}, ws.planSetCalls)
	require.Equal(t, uiInputModePlan, u.mode)
	require.Empty(t, ws.setMainCalledWith, "palette plan entry must not switch ACP agents")

	// Typed /plan still executes through commands.execute even though the
	// palette row is hidden.
	infos := submitSidebandCommand(t, u, "/plan off")
	require.Equal(t, []string{"/plan off"}, ws.executeCalls)
	require.Empty(t, ws.runPrompts)
	require.NotEmpty(t, infos)
}

func TestNativePlanPaletteShowsSlashWhenUnavailable(t *testing.T) {
	u, ws := newNativePlanUI(t, false)
	plan := dshPlanAgentCommand()
	ws.merged = []workspace.AgentCommand{plan}
	ws.sideband = []workspace.AgentCommand{plan}

	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "/plan")
	require.NotContains(t, rendered, "Plan Mode")
}

// ansiStrip removes ANSI styling for badge text assertions.
func ansiStrip(s string) string {
	out := make([]rune, 0, len(s))
	inEsc := false
	for _, r := range s {
		if r == '\x1b' {
			inEsc = true
			continue
		}
		if inEsc {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEsc = false
			}
			continue
		}
		out = append(out, r)
	}
	return string(out)
}
