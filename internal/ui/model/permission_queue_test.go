package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/stretchr/testify/require"
)

type permissionQueueWorkspace struct {
	*countingWorkspace
	resolve     bool
	deniedIDs   []string
	grantedIDs  []string
	optionCalls int
}

func (w *permissionQueueWorkspace) Config() *config.Config {
	return &config.Config{Options: &config.Options{TUI: &config.TUIOptions{}}}
}

func (w *permissionQueueWorkspace) PermissionDeny(perm permission.PermissionRequest) bool {
	w.deniedIDs = append(w.deniedIDs, perm.ID)
	return w.resolve
}

func (w *permissionQueueWorkspace) PermissionGrant(perm permission.PermissionRequest) bool {
	w.grantedIDs = append(w.grantedIDs, perm.ID)
	return w.resolve
}

func (w *permissionQueueWorkspace) PermissionGrantPersistent(permission.PermissionRequest) bool {
	return w.resolve
}

func (w *permissionQueueWorkspace) PermissionSelectOption(permission.PermissionRequest, string) bool {
	w.optionCalls++
	return w.resolve
}

func newPermissionQueueUI(t *testing.T) (*UI, *permissionQueueWorkspace) {
	t.Helper()
	pinTTLs(t)
	ws := &permissionQueueWorkspace{countingWorkspace: &countingWorkspace{ready: true}, resolve: true}
	u := newBusyUI(ws.countingWorkspace)
	u.com.Workspace = ws
	return u, ws
}

func TestPermissionRequestsQueueInsteadOfReplacing(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")

	u, ws := newPermissionQueueUI(t)
	perm1 := permission.PermissionRequest{ID: "perm-1", SessionID: "s1", ToolCallID: "tool-call-perm-1", ToolName: "bash"}
	first := dialog.NewPermissions(u.com, perm1)
	u.dialog.OpenDialog(first)

	_, _ = u.Update(permissionEvent("perm-2"))
	active, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	require.True(t, ok)
	require.Same(t, first, active, "a concurrent request must not replace the open modal")
	require.Len(t, u.permissionQueue, 1)
	require.Equal(t, "perm-2", u.permissionQueue[0].ID)

	// Esc on the first denies it and promotes the queued request.
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, []string{"perm-1"}, ws.deniedIDs)
	second, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	require.True(t, ok)
	require.Equal(t, "perm-2", second.RequestID())
	require.Empty(t, u.permissionQueue)
	_ = cmd
}

func TestPermissionResponseWarnsWhenResolutionLosesRace(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")

	u, ws := newPermissionQueueUI(t)
	ws.resolve = false
	perm := permission.PermissionRequest{ID: "perm-1", SessionID: "s1", ToolCallID: "tool-call-perm-1", ToolName: "bash"}
	u.dialog.OpenDialog(dialog.NewPermissions(u.com, perm))
	require.True(t, u.dialog.ContainsDialog(dialog.PermissionsID))

	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID), "the modal closes even if resolution lost the race")
	var info *util.InfoMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(util.InfoMsg); ok {
			info = &msg
		}
	}
	require.NotNil(t, info)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "already resolved")
}

func TestPermissionTimeoutShowsNoticeAndAdvancesQueue(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")

	u, _ := newPermissionQueueUI(t)
	_, _ = u.Update(permissionEvent("perm-1"))
	_, _ = u.Update(permissionEvent("perm-2"))

	// The queued request times out while the first modal is still open.
	cmd := u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-2",
		Denied:     true,
		TimedOut:   true,
	})
	var info *util.InfoMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(util.InfoMsg); ok {
			info = &msg
		}
	}
	require.NotNil(t, info, "auto-deny due to timeout is user-visible")
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "timed out")
	require.Contains(t, info.Msg, "denied")
	require.Contains(t, info.Msg, "bash")
	require.Empty(t, u.permissionQueue)
	active, ok := u.dialog.Dialog(dialog.PermissionsID).(*dialog.Permissions)
	require.True(t, ok, "the unrelated active modal stays open")
	require.Equal(t, "perm-1", active.RequestID())

	// A timeout of the active request closes it too and reports the notice.
	cmd = u.handlePermissionNotification(permission.PermissionNotification{
		ToolCallID: "tool-call-perm-1",
		Denied:     true,
		TimedOut:   true,
	})
	require.False(t, u.dialog.ContainsDialog(dialog.PermissionsID))
	var activeInfo *util.InfoMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(util.InfoMsg); ok {
			activeInfo = &msg
		}
	}
	require.NotNil(t, activeInfo)
	require.Contains(t, activeInfo.Msg, "timed out")
}

// Ensure Update routes a timed-out notification through the status bar.
func TestPermissionTimeoutNotificationThroughUpdate(t *testing.T) {
	t.Setenv("CRUSH_PERMISSIONS_PIPED", "")

	u, _ := newPermissionQueueUI(t)
	_, _ = u.Update(permissionEvent("perm-1"))
	_, cmd := u.Update(pubsub.Event[permission.PermissionNotification]{
		Type: pubsub.UpdatedEvent,
		Payload: permission.PermissionNotification{
			ToolCallID: "tool-call-perm-1",
			Denied:     true,
			TimedOut:   true,
		},
	})
	for _, leaf := range batchLeaves(cmd) {
		if msg := leaf(); msg != nil {
			_, _ = u.Update(msg)
		}
	}
	require.Equal(t, util.InfoTypeWarn, u.status.msg.Type)
	require.Contains(t, u.status.msg.Msg, "timed out")
}
