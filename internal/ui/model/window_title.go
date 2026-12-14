package model

import (
	"strings"

	"github.com/charmbracelet/crush/internal/home"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

const (
	// windowTitleFallbackAgent names the app when the connected agent did not
	// advertise a name.
	windowTitleFallbackAgent = "crush"
	// windowTitleAttentionMark prefixes the title while an approval is
	// pending. It reads as a status dot in terminal title bars.
	windowTitleAttentionMark = "● "
)

// formatWindowTitle builds the terminal title from the connected agent and
// the working directory. The attention mark is prepended only while a
// permission request is waiting for an answer.
func formatWindowTitle(agent, cwd string, attention bool) string {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		agent = windowTitleFallbackAgent
	}
	cwd = strings.TrimSpace(cwd)

	title := agent
	if cwd != "" {
		title += " — " + home.Short(cwd)
	}
	if attention {
		title = windowTitleAttentionMark + title
	}
	return title
}

// agentDisplayName returns the connected agent's advertised name, falling
// back to its title, or an empty string when the workspace reports neither.
func (m *UI) agentDisplayName() string {
	if m.com == nil || m.com.Workspace == nil {
		return ""
	}
	host, ok := m.com.Workspace.(workspace.AgentProfileHost)
	if !ok {
		return ""
	}
	name, title, _, _, _ := host.AgentIdentity()
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	return strings.TrimSpace(title)
}

// windowTitle computes the terminal title from the current workspace and
// permission state, so changes to either show up on the next frame.
func (m *UI) windowTitle() string {
	var cwd string
	if m.com != nil && m.com.Workspace != nil {
		cwd = m.com.Workspace.WorkingDir()
	}
	return formatWindowTitle(m.agentDisplayName(), cwd, m.permissionAttention())
}

// permissionAttention reports whether a permission request is still awaiting
// a decision. The pending-request set covers requests that arrive while the
// permissions dialog is suppressed (for example CRUSH_PERMISSIONS_PIPED); an
// open permissions dialog is also treated as pending for minimally built
// models.
func (m *UI) permissionAttention() bool {
	if len(m.pendingPermissions) > 0 {
		return true
	}
	return m.dialog != nil && m.dialog.ContainsDialog(dialog.PermissionsID)
}

// trackPermissionRequest records a pending permission request. Replays of
// the same request refresh their entry without changing the attention state.
func (m *UI) trackPermissionRequest(req permission.PermissionRequest) {
	key := req.ToolCallID
	if key == "" {
		key = req.ID
	}
	if key == "" {
		return
	}
	if m.pendingPermissions == nil {
		m.pendingPermissions = make(map[string]struct{})
	}
	m.pendingPermissions[key] = struct{}{}
}

// resolvePermissionAttention clears a pending request once a final
// permission notification arrives. Initial pending notifications are ignored.
func (m *UI) resolvePermissionAttention(notification permission.PermissionNotification) {
	if len(m.pendingPermissions) == 0 {
		return
	}
	if notification.ToolCallID == "" {
		clear(m.pendingPermissions)
		return
	}
	delete(m.pendingPermissions, notification.ToolCallID)
}
