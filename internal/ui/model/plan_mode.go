package model

import (
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// nativePlanSetTimeout bounds one sideband plan.set round trip.
const nativePlanSetTimeout = 15 * time.Second

// nativePlanSwitchedMsg carries the result of an asynchronous sideband
// plan.set request back into Update.
type nativePlanSwitchedMsg struct {
	sessionID   string
	active      bool
	targetMode  uiInputMode
	targetPerm  permission.PermissionMode
	changePerm  bool
	state       workspace.PlanModeState
	err         error
	prevMode    uiInputMode
	prevPerm    permission.PermissionMode
	prevState   workspace.PlanModeState
	prevKnown   bool
	prevSession string
}

// planModeHost returns the workspace's sideband plan host when the plan
// feature is currently available and its notification channel is subscribed.
func (m *UI) planModeHost() (workspace.PlanModeHost, bool) {
	if m.com == nil || m.com.Workspace == nil {
		return nil, false
	}
	host, ok := m.com.Workspace.(workspace.PlanModeHost)
	if !ok || !host.PlanModeAvailable() {
		return nil, false
	}
	return host, true
}

// effectivePlanModeActive maps the sideband plan state to its effective target:
// a pending selection targets the opposite of the logged active flag.
func effectivePlanModeActive(state workspace.PlanModeState) bool {
	if state.Pending {
		return !state.Active
	}
	return state.Active
}

// nativePlanModeOwnsPlan reports whether the current session's plan mode is
// owned by DSH's native plan mode (and therefore must not use Crush's local
// CRUSH_PLAN_READY handoff/sentinel).
func (m *UI) nativePlanModeOwnsPlan() bool {
	if m.session == nil {
		return false
	}
	if _, ok := m.planModeHost(); ok {
		return true
	}
	return m.nativePlanKnown && m.nativePlanSessionID == m.session.ID
}

// applyNativePlanState stores one session's plan state and reflects its
// effective target in the input-mode badge and editor prompt.
func (m *UI) applyNativePlanState(sessionID string, state workspace.PlanModeState) {
	if m.session == nil || m.session.ID != sessionID {
		return
	}
	m.nativePlanSessionID = sessionID
	m.nativePlanState = state
	m.nativePlanKnown = true
	active := effectivePlanModeActive(state)
	if active {
		m.mode = uiInputModePlan
		m.modeAdopted = false
		m.setPlanReadyPending("")
		if _, ok := m.activeInline.(*dialog.PlanHandoffInline); ok {
			m.activeInline = nil
			m.textarea.Focus()
		}
		m.setEditorPrompt(m.permModeCached())
		m.invalidateFrames()
		return
	}
	changed := m.mode == uiInputModePlan
	if changed {
		m.mode = uiInputModeCode
		m.modeAdopted = false
		m.setPlanReadyPending("")
		if _, ok := m.activeInline.(*dialog.PlanHandoffInline); ok {
			m.activeInline = nil
			m.textarea.Focus()
		}
	}
	if changed {
		m.setEditorPrompt(m.permModeCached())
		m.invalidateFrames()
	}
}

// clearNativePlanState forgets the cached native plan state for the current
// session. When leavePlan is true and the UI was showing a native plan badge,
// it drops back to code without calling the server (used for disconnect and
// session switches where DSH plan state is session-scoped).
func (m *UI) clearNativePlanState(leavePlan bool) {
	wasNative := m.nativePlanKnown && m.session != nil && m.nativePlanSessionID == m.session.ID
	m.nativePlanSessionID = ""
	m.nativePlanState = workspace.PlanModeState{}
	m.nativePlanKnown = false
	if leavePlan && wasNative && m.mode == uiInputModePlan {
		m.mode = uiInputModeCode
		m.modeAdopted = false
		m.setPlanReadyPending("")
		if _, ok := m.activeInline.(*dialog.PlanHandoffInline); ok {
			m.activeInline = nil
			m.textarea.Focus()
		}
		m.setEditorPrompt(m.permModeCached())
		m.invalidateFrames()
	}
}

// syncNativePlanStateForSession adopts cached sideband plan state when a
// session is loaded/switched. When the feature is available but no state has
// been fetched yet, the badge stays in code mode until plan/update arrives.
func (m *UI) syncNativePlanStateForSession(sessionID string) {
	host, ok := m.planModeHost()
	if !ok {
		wasNative := m.nativePlanKnown && m.nativePlanSessionID == sessionID
		m.nativePlanSessionID = ""
		m.nativePlanState = workspace.PlanModeState{}
		m.nativePlanKnown = false
		if wasNative && m.mode == uiInputModePlan {
			m.mode = uiInputModeCode
			m.modeAdopted = false
			m.setEditorPrompt(m.permModeCached())
			m.invalidateFrames()
		}
		return
	}
	if sessionID == "" {
		m.clearNativePlanState(true)
		return
	}
	m.nativePlanSessionID = sessionID
	m.nativePlanKnown = false
	m.nativePlanState = workspace.PlanModeState{}
	if state, ok := host.PlanModeState(sessionID); ok {
		m.applyNativePlanState(sessionID, state)
		return
	}
	if m.mode == uiInputModePlan {
		m.mode = uiInputModeCode
		m.modeAdopted = false
		m.setPlanReadyPending("")
		m.setEditorPrompt(m.permModeCached())
		m.invalidateFrames()
	}
}

// handlePlanModeUpdate applies one sideband plan/update workspace event.
func (m *UI) handlePlanModeUpdate(update workspace.PlanModeUpdate) []tea.Cmd {
	sessionID := strings.TrimSpace(update.SessionID)
	if sessionID == "" {
		return nil
	}
	if m.session == nil || sessionID != m.session.ID {
		return nil
	}
	if _, ok := m.planModeHost(); !ok {
		// Feature disconnected or unavailable: clean up native UI state.
		if m.nativePlanSessionID == sessionID || m.nativePlanKnown {
			m.clearNativePlanState(true)
			m.refreshPlanPalette()
		}
		return nil
	}
	m.applyNativePlanState(sessionID, update.State)
	m.refreshPlanPalette()
	return nil
}

// refreshPlanPalette rebuilds an open command palette so native plan
// availability and hidden /plan rows stay current.
func (m *UI) refreshPlanPalette() {
	if m.dialog == nil {
		return
	}
	dia := m.dialog.Dialog(dialog.CommandsID)
	if dia == nil {
		return
	}
	palette, ok := dia.(*dialog.Commands)
	if !ok {
		return
	}
	if host, ok := m.com.Workspace.(workspace.CommandHost); ok && m.session != nil {
		palette.SetAgentCommands(host.Commands(m.session.ID))
		return
	}
	palette.Refresh()
}

// toggleNativePlanMode advances Shift+Tab when the sideband DSH plan feature
// is available: entering plan calls plan.set true, leaving plan calls
// plan.set false and moves to the YOLO/code rung without touching ACP agents.
func (m *UI) toggleNativePlanMode(host workspace.PlanModeHost) tea.Cmd {
	m.syncSidebandPermissionPresentation()
	sessionID := m.currentSessionID()
	if sessionID == "" {
		return util.ReportWarn("Open a session before switching to plan mode.")
	}
	if m.mode == uiInputModePlan {
		return m.leaveNativePlanMode(host, sessionID)
	}
	if m.yoloActive() {
		if m.sidebandPermissionPresetsActive() {
			return m.toggleSidebandYoloPresetAndReport(sessionID, "input mode: code")
		}
		m.setYolo(false)
		return util.ReportInfo("input mode: code")
	}
	return m.setNativePlanMode(host, sessionID, true, uiInputModePlan, m.permModeCached(), false)
}

// leaveNativePlanMode exits DSH plan mode and lands on the same next rung as
// the local Shift+Tab cycle: YOLO (or a carried sysadmin/yolo permission)
// coding. With sideband presets the YOLO rung is the danger-full-access preset.
func (m *UI) leaveNativePlanMode(host workspace.PlanModeHost, sessionID string) tea.Cmd {
	m.syncSidebandPermissionPresentation()
	targetPerm := m.permModeCached()
	changePerm := false
	if m.sidebandPermissionPresetsActive() {
		targetPerm = permission.PermissionModeYolo
		changePerm = !m.sidebandYoloEnabled()
	} else if targetPerm == permission.PermissionModeNormal {
		targetPerm = permission.PermissionModeYolo
		changePerm = true
	}
	return m.setNativePlanMode(host, sessionID, false, uiInputModeCode, targetPerm, changePerm)
}

// togglePlanModeAction toggles DSH plan mode specifically for the palette
// "Plan Mode" item, without cycling unrelated YOLO/code rungs.
func (m *UI) togglePlanModeAction() tea.Cmd {
	if m.isAgentBusy() || m.modeSwitching {
		return util.ReportWarn("Agent is busy, please wait before switching input mode...")
	}
	m.syncSidebandPermissionPresentation()
	host, ok := m.planModeHost()
	if !ok {
		return m.toggleInputMode()
	}
	sessionID := m.currentSessionID()
	if sessionID == "" {
		return util.ReportWarn("Open a session before switching to plan mode.")
	}
	if m.mode == uiInputModePlan {
		return m.setNativePlanMode(host, sessionID, false, uiInputModeCode, m.permModeCached(), false)
	}
	return m.setNativePlanMode(host, sessionID, true, uiInputModePlan, m.permModeCached(), false)
}

// setNativePlanMode runs sideband plan.set off the Update goroutine. The
// input mode and permission badge are only changed after success; failures
// roll back any state a racing notification may have touched.
func (m *UI) setNativePlanMode(host workspace.PlanModeHost, sessionID string, active bool, targetMode uiInputMode, targetPerm permission.PermissionMode, changePerm bool) tea.Cmd {
	msg := nativePlanSwitchedMsg{
		sessionID:   sessionID,
		active:      active,
		targetMode:  targetMode,
		targetPerm:  targetPerm,
		changePerm:  changePerm,
		prevMode:    m.mode,
		prevPerm:    m.permModeCached(),
		prevState:   m.nativePlanState,
		prevKnown:   m.nativePlanKnown,
		prevSession: m.nativePlanSessionID,
	}
	m.modeSwitching = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), nativePlanSetTimeout)
		defer cancel()
		state, err := host.SetPlanMode(ctx, sessionID, active)
		msg.state = state
		msg.err = err
		return msg
	}
}

// handleNativePlanSwitched finalizes a sideband plan.set round trip.
func (m *UI) handleNativePlanSwitched(msg nativePlanSwitchedMsg) []tea.Cmd {
	if msg.err != nil {
		if m.session != nil && m.session.ID == msg.sessionID {
			m.mode = msg.prevMode
			m.nativePlanState = msg.prevState
			m.nativePlanKnown = msg.prevKnown
			m.nativePlanSessionID = msg.prevSession
			m.setEditorPrompt(msg.prevPerm)
			m.invalidateFrames()
		}
		verb := "leave"
		if msg.active {
			verb = "enter"
		}
		return []tea.Cmd{util.ReportWarn("Could not " + verb + " plan mode: " + util.FormatError(msg.err))}
	}
	if m.session == nil || m.session.ID != msg.sessionID {
		return nil
	}
	var cmds []tea.Cmd
	sidebandPresetPending := false
	if msg.changePerm {
		if m.sidebandPermissionPresetsActive() {
			// The YOLO rung is the DSH danger-full-access preset through
			// permissions.set, never ACP session/set_mode.
			cmds = append(cmds, m.setSidebandYoloPresetAndReport(msg.sessionID, true, "input mode: code"))
			sidebandPresetPending = msg.targetPerm == permission.PermissionModeYolo
		} else {
			m.setPermissionMode(msg.targetPerm)
		}
	}
	m.applyNativePlanState(msg.sessionID, msg.state)
	switch {
	case m.mode == uiInputModePlan:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypePlan, Msg: planModeBannerMsg}))
	case sidebandPresetPending:
		// The preset result announces the YOLO banner on success.
	case msg.targetPerm == permission.PermissionModeSysadmin:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypeSysadmin, Msg: sysadminModeBannerMsg}))
	case msg.targetPerm == permission.PermissionModeYolo:
		cmds = append(cmds, util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg}))
	default:
		cmds = append(cmds, util.ReportInfo("input mode: code"))
	}
	if msg.state.Pending {
		cmds = append(cmds, util.ReportInfo("Plan mode change is pending until the next step."))
	}
	return cmds
}
