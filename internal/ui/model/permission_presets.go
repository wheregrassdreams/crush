package model

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// permissionPresetSetTimeout bounds the async sideband permissions.set call.
const permissionPresetSetTimeout = 15 * time.Second

// permissionPresetSetMsg carries the result of an asynchronous sideband
// permissions.set request back to Update.
type permissionPresetSetMsg struct {
	SessionID string
	PresetID  string
	Name      string
	Err       error
	// YoloToggle marks a YOLO shortcut toggle (Alt+Y, the palette toggle, or
	// the Shift+Tab YOLO rung) rather than an explicit picker selection.
	YoloToggle bool
	// YoloOn reports whether the toggle turned danger-full-access on.
	YoloOn bool
	// OffMessage overrides the announcement when a YOLO toggle turns off.
	OffMessage string
}

// sidebandPermissionHost returns the workspace permission preset host and a
// non-empty catalog. ok=false means sideband presets do not own permission
// policy and the local Normal/YOLO/Sysadmin modes remain in charge.
func (m *UI) sidebandPermissionHost() (workspace.PermissionPresetHost, workspace.PermissionPresetCatalog, bool) {
	if m == nil || m.com == nil || m.com.Workspace == nil {
		return nil, workspace.PermissionPresetCatalog{}, false
	}
	host, ok := m.com.Workspace.(workspace.PermissionPresetHost)
	if !ok || host == nil {
		return nil, workspace.PermissionPresetCatalog{}, false
	}
	catalog := host.PermissionPresetCatalog()
	if len(catalog.Options) == 0 && len(catalog.DefaultOptions) == 0 {
		return nil, workspace.PermissionPresetCatalog{}, false
	}
	return host, catalog, true
}

func (m *UI) sidebandPermissionPresetsActive() bool {
	_, _, ok := m.sidebandPermissionHost()
	return ok
}

func permissionPresetOptions(catalog workspace.PermissionPresetCatalog) []workspace.PermissionPreset {
	if len(catalog.Options) > 0 {
		return catalog.Options
	}
	return catalog.DefaultOptions
}

// sidebandPermissionCurrent returns the current preset id and the host/catalog
// when sideband presets are active. It reads only the cached workspace state.
func (m *UI) sidebandPermissionCurrent() (string, workspace.PermissionPresetHost, workspace.PermissionPresetCatalog, bool) {
	host, catalog, ok := m.sidebandPermissionHost()
	if !ok {
		return "", nil, workspace.PermissionPresetCatalog{}, false
	}
	current := ""
	if state, ok := host.PermissionPresetState(m.currentSessionID()); ok {
		current = strings.TrimSpace(state.Current)
	}
	if current == "" {
		current = strings.TrimSpace(catalog.Current)
	}
	if current == "" {
		current = strings.TrimSpace(catalog.DefaultPreset)
	}
	return current, host, catalog, true
}

func sidebandPermissionPresentationMode(presetID string) permission.PermissionMode {
	if strings.EqualFold(strings.TrimSpace(presetID), workspace.PermissionPresetDangerFullAccess) {
		return permission.PermissionModeYolo
	}
	return permission.PermissionModeNormal
}

func (m *UI) rememberPermissionPreset(sessionID, presetID string) {
	presetID = strings.TrimSpace(presetID)
	if presetID == "" || strings.EqualFold(presetID, workspace.PermissionPresetDangerFullAccess) {
		return
	}
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	if sessionID == "" {
		return
	}
	if m.permissionPresetRestore == nil {
		m.permissionPresetRestore = make(map[string]string)
	}
	m.permissionPresetRestore[sessionID] = presetID
}

// applySidebandPermissionPresetPresentation mirrors a sideband preset into the
// local badge/prompt cache. It never calls PermissionSetMode/session/set_mode:
// danger-full-access maps to YOLO presentation and every other preset maps to
// normal presentation.
func (m *UI) applySidebandPermissionPresetPresentation(sessionID, presetID string) {
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	m.rememberPermissionPreset(sessionID, presetID)
	mode := sidebandPermissionPresentationMode(presetID)
	prev := m.permModeCached()
	m.permModeCache.set(mode)
	if prev != mode {
		m.busyFetchGen++
		if m.com != nil && m.com.Styles != nil {
			m.invalidateFrames()
		}
	}
	m.setEditorPrompt(mode)
}

// syncSidebandPermissionPresentation reads the cached sideband preset state
// and mirrors it into local UI presentation. It reports whether sideband
// presets are active.
func (m *UI) syncSidebandPermissionPresentation() bool {
	current, _, _, ok := m.sidebandPermissionCurrent()
	if !ok {
		return false
	}
	m.applySidebandPermissionPresetPresentation(m.currentSessionID(), current)
	return true
}

// sidebandYoloEnabled reports whether the current sideband preset is
// danger-full-access.
func (m *UI) sidebandYoloEnabled() bool {
	current, _, _, ok := m.sidebandPermissionCurrent()
	return ok && strings.EqualFold(current, workspace.PermissionPresetDangerFullAccess)
}

// sidebandRestorePreset chooses the non-danger preset restored when YOLO turns
// off: the remembered previous preset, else workspace-write when available,
// else the catalog default, else the first selectable non-danger preset.
func (m *UI) sidebandRestorePreset(sessionID string, catalog workspace.PermissionPresetCatalog) string {
	presets := permissionPresetOptions(catalog)
	valid := func(id string) bool {
		id = strings.TrimSpace(id)
		if id == "" || strings.EqualFold(id, workspace.PermissionPresetDangerFullAccess) {
			return false
		}
		for _, preset := range presets {
			if strings.EqualFold(strings.TrimSpace(preset.ID), id) {
				return preset.Available
			}
		}
		return false
	}
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	if candidate := strings.TrimSpace(m.permissionPresetRestore[sessionID]); valid(candidate) {
		return candidate
	}
	if valid(workspace.PermissionPresetWorkspaceWrite) {
		return workspace.PermissionPresetWorkspaceWrite
	}
	if valid(catalog.DefaultPreset) {
		return strings.TrimSpace(catalog.DefaultPreset)
	}
	for _, preset := range presets {
		id := strings.TrimSpace(preset.ID)
		if preset.Available && id != "" && !strings.EqualFold(id, workspace.PermissionPresetDangerFullAccess) {
			return id
		}
	}
	return workspace.PermissionPresetWorkspaceWrite
}

func permissionPresetDisplayName(catalog workspace.PermissionPresetCatalog, id string) string {
	for _, preset := range permissionPresetOptions(catalog) {
		if strings.EqualFold(strings.TrimSpace(preset.ID), strings.TrimSpace(id)) {
			if name := preset.DisplayName(); name != "" {
				return name
			}
		}
	}
	return strings.TrimSpace(id)
}

// setPermissionPresetCmd runs one permissions.set round trip off the Update
// goroutine.
func (m *UI) setPermissionPresetCmd(host workspace.PermissionPresetHost, msg permissionPresetSetMsg) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), permissionPresetSetTimeout)
		defer cancel()
		msg.Err = host.SetPermissionPreset(ctx, msg.SessionID, msg.PresetID)
		return msg
	}
}

// setPermissionPresetAndReport selects a sideband preset off the Update
// goroutine. It never routes through PermissionSetMode (which would send the
// unsupported ACP session/set_mode to DSH).
func (m *UI) setPermissionPresetAndReport(sessionID, presetID, name string) tea.Cmd {
	name = strings.TrimSpace(name)
	if name == "" {
		name = presetID
	}
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	if m.com == nil || m.com.Workspace == nil {
		return util.ReportWarn("The connected workspace does not support permission presets.")
	}
	host, ok := m.com.Workspace.(workspace.PermissionPresetHost)
	if !ok {
		return util.ReportWarn("The connected workspace does not support permission presets.")
	}
	if strings.EqualFold(strings.TrimSpace(presetID), workspace.PermissionPresetDangerFullAccess) {
		// Remember the policy to restore when this full-access preset is
		// later toggled off.
		if current, _, _, ok := m.sidebandPermissionCurrent(); ok {
			m.rememberPermissionPreset(sessionID, current)
		}
	}
	return m.setPermissionPresetCmd(host, permissionPresetSetMsg{
		SessionID: sessionID,
		PresetID:  presetID,
		Name:      name,
	})
}

// setSidebandYoloPresetAndReport sets or clears danger-full-access through
// permissions.set. Turning it on remembers the previous non-danger preset;
// turning it off restores that preset (or workspace-write when unknown).
func (m *UI) setSidebandYoloPresetAndReport(sessionID string, on bool, offMessage string) tea.Cmd {
	current, host, catalog, ok := m.sidebandPermissionCurrent()
	if !ok {
		return util.ReportWarn("The connected workspace does not support permission presets.")
	}
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	if sessionID == "" {
		return util.ReportWarn("Open a session before switching permission presets.")
	}
	targetID := workspace.PermissionPresetDangerFullAccess
	if on {
		m.rememberPermissionPreset(sessionID, current)
	} else {
		targetID = m.sidebandRestorePreset(sessionID, catalog)
	}
	return m.setPermissionPresetCmd(host, permissionPresetSetMsg{
		SessionID:  sessionID,
		PresetID:   targetID,
		Name:       permissionPresetDisplayName(catalog, targetID),
		YoloToggle: true,
		YoloOn:     on,
		OffMessage: offMessage,
	})
}

// toggleSidebandYoloPresetAndReport flips danger-full-access on or off based
// on the current cached preset state.
func (m *UI) toggleSidebandYoloPresetAndReport(sessionID string, offMessage string) tea.Cmd {
	if m.sidebandYoloEnabled() {
		return m.setSidebandYoloPresetAndReport(sessionID, false, offMessage)
	}
	return m.setSidebandYoloPresetAndReport(sessionID, true, offMessage)
}

// handlePermissionPresetSet reports the outcome of a sideband preset change
// and synchronizes local badge/prompt/picker state only on success. A failed
// permissions.set warns and leaves the previous state in place.
func (m *UI) handlePermissionPresetSet(msg permissionPresetSetMsg) []tea.Cmd {
	if msg.Err != nil {
		text := util.SanitizeLine(msg.Err.Error())
		name := msg.Name
		if name == "" {
			name = msg.PresetID
		}
		if text == "" {
			text = "permission preset could not be changed"
		}
		return []tea.Cmd{util.ReportWarn(fmt.Sprintf("Could not set permission preset %s: %s", name, text))}
	}
	sessionID := msg.SessionID
	if sessionID == "" {
		sessionID = m.currentSessionID()
	}
	m.applySidebandPermissionPresetPresentation(sessionID, msg.PresetID)
	m.refreshPermissionModeDialog()
	m.refreshCommandsPalette()
	if m.com != nil && m.com.Styles != nil {
		m.invalidateFrames()
	}
	name := msg.Name
	if name == "" {
		name = msg.PresetID
	}
	if msg.YoloToggle {
		if msg.YoloOn {
			return []tea.Cmd{util.CmdHandler(util.InfoMsg{Type: util.InfoTypeYolo, Msg: yoloModeBannerMsg})}
		}
		text := msg.OffMessage
		if text == "" {
			text = "Yolo mode disabled"
		}
		return []tea.Cmd{util.ReportInfo(text)}
	}
	return []tea.Cmd{util.ReportInfo("Permission preset: " + name)}
}

// refreshPermissionModeDialog rebuilds an open permission picker so its
// current highlight tracks the latest sideband preset state.
func (m *UI) refreshPermissionModeDialog() {
	if m.dialog == nil {
		return
	}
	if d, ok := m.dialog.Dialog(dialog.PermissionModeID).(*dialog.PermissionMode); ok && d != nil {
		d.Refresh()
	}
}

// refreshCommandsPalette rebuilds an open command palette so capability-gated
// entries and nativized slash merges stay current.
func (m *UI) refreshCommandsPalette() {
	if m.dialog == nil {
		return
	}
	if d, ok := m.dialog.Dialog(dialog.CommandsID).(*dialog.Commands); ok && d != nil {
		d.Refresh()
	}
}

// handlePermissionPresetsUpdate refreshes an open picker and synchronizes the
// local badge/prompt with sideband catalog or current-state changes.
func (m *UI) handlePermissionPresetsUpdate(msg workspace.PermissionPresetsUpdate) []tea.Cmd {
	currentSession := m.currentSessionID()
	stateForCurrent := msg.StateChanged && (msg.SessionID == "" || msg.SessionID == currentSession) &&
		strings.TrimSpace(msg.State.Current) != ""
	if stateForCurrent {
		m.applySidebandPermissionPresetPresentation(msg.SessionID, msg.State.Current)
	} else if msg.SessionID == "" || msg.SessionID == currentSession {
		m.syncSidebandPermissionPresentation()
	}
	m.refreshPermissionModeDialog()
	if msg.CatalogChanged {
		m.refreshCommandsPalette()
	}
	if m.dialog != nil && m.com != nil && m.com.Styles != nil &&
		(m.dialog.ContainsDialog(dialog.PermissionModeID) || msg.CatalogChanged) {
		m.invalidateFrames()
	}
	return nil
}

// handleApprovalMetadata caches advisory sideband approval metadata and
// enriches matching pending permission dialogs/queued requests. It never
// answers or opens a permission request.
func (m *UI) handleApprovalMetadata(meta workspace.ApprovalMetadata) []tea.Cmd {
	if meta.CallID == "" && meta.ApprovalID == "" {
		return nil
	}
	if m.approvalMetadata == nil {
		m.approvalMetadata = make(map[string]permission.ApprovalMetadata)
	}
	if meta.CallID != "" {
		m.approvalMetadata[meta.CallID] = meta
	}
	if meta.ApprovalID != "" {
		m.approvalMetadata[meta.ApprovalID] = meta
	}
	m.applyApprovalMetadataToPending(meta)
	return nil
}

func (m *UI) approvalMetadataForRequest(req permission.PermissionRequest) (permission.ApprovalMetadata, bool) {
	if len(m.approvalMetadata) == 0 {
		return permission.ApprovalMetadata{}, false
	}
	for _, key := range []string{req.ToolCallID, req.ID, req.ApprovalID} {
		if key == "" {
			continue
		}
		meta, ok := m.approvalMetadata[key]
		if !ok {
			continue
		}
		if meta.MatchesApproval(req.ToolCallID, req.ApprovalID) ||
			meta.MatchesApproval(req.ID, req.ApprovalID) {
			return meta, true
		}
	}
	return permission.ApprovalMetadata{}, false
}

func (m *UI) applyApprovalMetadataToPending(meta permission.ApprovalMetadata) {
	changed := false
	if m.dialog != nil {
		if d, ok := m.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions); ok && d != nil {
			if d.ApplyApprovalMetadata(meta) {
				changed = true
			}
		}
	}
	for i := range m.permissionQueue {
		req := &m.permissionQueue[i]
		if !meta.MatchesApproval(req.ToolCallID, req.ApprovalID) &&
			!meta.MatchesApproval(req.ID, req.ApprovalID) {
			continue
		}
		if permission.ApplyApprovalMetadata(req, meta) {
			changed = true
		}
	}
	if changed && m.com != nil && m.com.Styles != nil {
		m.invalidateFrames()
	}
}

func (m *UI) forgetApprovalMetadata(toolCallID string) {
	if toolCallID == "" || len(m.approvalMetadata) == 0 {
		return
	}
	for key, meta := range m.approvalMetadata {
		if key == toolCallID || meta.CallID == toolCallID {
			delete(m.approvalMetadata, key)
		}
	}
}
