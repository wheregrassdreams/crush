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
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), permissionPresetSetTimeout)
		defer cancel()
		err := host.SetPermissionPreset(ctx, sessionID, presetID)
		return permissionPresetSetMsg{
			SessionID: sessionID,
			PresetID:  presetID,
			Name:      name,
			Err:       err,
		}
	}
}

// handlePermissionPresetSet reports the outcome of a sideband preset change.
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
	if m.com != nil && m.com.Styles != nil {
		m.invalidateFrames()
	}
	name := msg.Name
	if name == "" {
		name = msg.PresetID
	}
	return []tea.Cmd{util.ReportInfo("Permission preset: " + name)}
}

// handlePermissionPresetsUpdate refreshes an open picker when the sideband
// catalog or current permission state changes.
func (m *UI) handlePermissionPresetsUpdate(msg workspace.PermissionPresetsUpdate) []tea.Cmd {
	if m.dialog == nil {
		return nil
	}
	if d, ok := m.dialog.Dialog(dialog.PermissionModeID).(*dialog.PermissionMode); ok && d != nil {
		d.Refresh()
		if m.com != nil && m.com.Styles != nil {
			m.invalidateFrames()
		}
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
