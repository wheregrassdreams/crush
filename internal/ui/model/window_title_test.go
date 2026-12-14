package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/stretchr/testify/require"
)

func TestFormatWindowTitle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		agent     string
		cwd       string
		attention bool
		want      string
	}{
		{"agent and cwd", "dsh", "/tmp/project", false, "dsh — /tmp/project"},
		{"attention mark", "dsh", "/tmp/project", true, "● dsh — /tmp/project"},
		{"empty agent falls back to crush", "", "/tmp/project", false, "crush — /tmp/project"},
		{"agent only", "dsh", "", false, "dsh"},
		{"trims fields", "  dsh  ", "  /tmp/project  ", false, "dsh — /tmp/project"},
		{"attention with empty cwd", "", "", true, "● crush"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, formatWindowTitle(tt.agent, tt.cwd, tt.attention))
		})
	}
}

// titleWorkspace adds mutable agent identity and working directory fields to
// the counting stub.
type titleWorkspace struct {
	countingWorkspace
	name  string
	title string
	cwd   string
}

func (w *titleWorkspace) AgentIdentity() (string, string, string, string, bool) {
	return w.name, w.title, "", "", false
}

func (w *titleWorkspace) AgentExtensions() []string { return nil }
func (w *titleWorkspace) AgentSkillPrefix() string  { return "" }

func (w *titleWorkspace) WorkingDir() string { return w.cwd }

func TestWindowTitleTracksAgentAndWorkingDir(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	ws := &titleWorkspace{
		countingWorkspace: countingWorkspace{ready: true},
		name:              "dsh",
		title:             "DeepSeek Harness",
		cwd:               "/tmp/project",
	}
	u.com.Workspace = ws

	require.Equal(t, "dsh — /tmp/project", u.windowTitle())

	ws.name = "claude"
	ws.cwd = "/tmp/other"
	require.Equal(t, "claude — /tmp/other", u.windowTitle(),
		"the title recomputes instead of caching the first agent or cwd")

	// A workspace that reports only a title still names the agent.
	ws.name = ""
	ws.title = "DeepSeek Harness"
	require.Equal(t, "DeepSeek Harness — /tmp/other", u.windowTitle())

	// Without any identity, the app name keeps the title meaningful.
	ws.title = ""
	require.Equal(t, "crush — /tmp/other", u.windowTitle())
}

func TestWindowTitleAttentionFollowsPermission(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")

	u := newProgramStatusUI(t)
	u.com.Workspace = permissionWorkspace{u.com.Workspace.(*countingWorkspace)}
	notifier := &recordingNotifier{}
	u.notifyBackend = notifier
	u.caps.ReportFocusEvents = true
	u.notifyWindowFocused = false

	base := u.windowTitle()
	require.False(t, strings.HasPrefix(base, windowTitleAttentionMark))
	require.Contains(t, base, "crush")

	_, _ = u.Update(permissionEvent("perm-1"))
	waiting := u.windowTitle()
	require.True(t, strings.HasPrefix(waiting, windowTitleAttentionMark),
		"a pending approval marks attention in the title")
	require.Equal(t, windowTitleAttentionMark+base, waiting)

	// A replayed request keeps the mark but does not stack prefixes.
	_, _ = u.Update(permissionEvent("perm-1"))
	require.Equal(t, waiting, u.windowTitle())

	// The initial pending notification is not a resolution.
	u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-1",
	})
	require.Equal(t, waiting, u.windowTitle(),
		"an unresolved notification must keep the attention mark")

	// A second pending request keeps attention until it resolves too.
	_, _ = u.Update(permissionEvent("perm-2"))
	u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-1",
		Granted:    true,
	})
	require.Equal(t, waiting, u.windowTitle(),
		"another approval is still pending")

	u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-2",
		Denied:     true,
	})
	require.Equal(t, base, u.windowTitle(),
		"clearing the last approval removes the attention mark")

	// A cancelled request clears attention the same way.
	_, _ = u.Update(permissionEvent("perm-3"))
	require.True(t, strings.HasPrefix(u.windowTitle(), windowTitleAttentionMark))
	u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-3",
		Cancelled:  true,
	})
	require.Equal(t, base, u.windowTitle())
}
