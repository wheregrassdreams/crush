package workspace

import (
	"context"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/capability"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
)

func TestWorkspaceSidebandPermissionPresetsCatalogCurrentAndSet(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	srv.setPermissionState("sess-a", "workspace-write", "workspace-write", "ask")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-a"))

	var setModeCalls int
	w.setModeCall = func(context.Context, acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
		setModeCalls++
		return acpsdk.SetSessionModeResponse{}, nil
	}

	conn := connectWorkspaceSideband(t, w, srv)
	require.Contains(t, conn.initRequestedFeatures(), "permissions")
	require.Contains(t, conn.subscribeChannels(), "permissions")
	require.True(t, w.SidebandPermissionsAvailable())
	require.True(t, w.SidebandFeatureAvailable("permissions"))
	obs := w.CapabilitySet().Get(capability.PermissionPresets)
	require.Equal(t, capability.Advertised, obs.State)
	require.Equal(t, capability.SourceSideband, obs.Source)
	require.True(t, w.Capabilities().PermissionPresets)

	host, ok := any(w).(PermissionPresetHost)
	require.True(t, ok)
	catalog := host.PermissionPresetCatalog()
	require.Equal(t, "workspace-write", catalog.DefaultPreset)
	require.Len(t, catalog.Options, 3)
	require.Equal(t, PermissionPreset{
		ID:          "read-only",
		Name:        "read-only",
		Description: "Preset read-only",
		Available:   true,
	}, catalog.Options[0])

	state, ok := host.PermissionPresetState("sess-a")
	require.True(t, ok)
	require.Equal(t, "workspace-write", state.Current)
	require.Equal(t, "workspace-write", state.Sandbox)
	require.Equal(t, "ask", state.Approval)
	require.NotNil(t, state.Option)
	require.Equal(t, "workspace-write", state.Option.ID)

	require.NoError(t, host.SetPermissionPreset(context.Background(), "sess-a", "read-only"))
	require.Zero(t, setModeCalls, "sideband preset selection must not send session/set_mode")
	calls := srv.permissionSetRequests()
	require.Len(t, calls, 1)
	require.Equal(t, "sess-a", calls[0]["sessionId"])
	require.Equal(t, "read-only", calls[0]["preset"])

	state, ok = host.PermissionPresetState("sess-a")
	require.True(t, ok)
	require.Equal(t, "read-only", state.Current)
	require.Equal(t, "read-only", state.Sandbox)
	require.Equal(t, "ask", state.Approval)
	require.NotNil(t, state.Option)
	require.Equal(t, "read-only", state.Option.ID)

	// Reserved and unknown presets are rejected without touching the server.
	require.ErrorIs(t, host.SetPermissionPreset(context.Background(), "sess-a", "custom"),
		ErrPermissionPresetUnavailable)
	require.ErrorIs(t, host.SetPermissionPreset(context.Background(), "sess-a", "not-a-preset"),
		ErrPermissionPresetUnavailable)
	require.Len(t, srv.permissionSetRequests(), 1)
}

func TestWorkspaceSidebandPermissionNotificationsAndReconnect(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	srv.setPermissionState("sess-a", "workspace-write", "workspace-write", "ask")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-a"))
	conn := connectWorkspaceSideband(t, w, srv)

	// permissions/changed updates the cached effective state.
	require.NoError(t, conn.pushPermissionChanged(map[string]any{
		"sessionId": "sess-a",
		"seq":       31,
		"current":   "read-only",
		"option": map[string]any{
			"value": "read-only", "name": "read-only", "description": "Preset read-only",
		},
		"sandbox":  "read-only",
		"approval": "never",
	}))
	waitWorkspaceCondition(t, "permission state changed", func() bool {
		state, ok := w.PermissionPresetState("sess-a")
		return ok && state.Current == "read-only" && state.Sandbox == "read-only" && state.Approval == "never"
	})
	state, _ := w.PermissionPresetState("sess-a")
	require.Equal(t, int64(31), state.Seq)

	// permissions/catalog-changed replaces the catalog.
	newOptions := []map[string]any{
		{"value": "read-only", "name": "read-only", "description": "Read only", "available": true},
		{"value": "locked", "name": "locked", "description": "Locked", "available": false},
	}
	srv.setPermissionOptions(newOptions, "read-only")
	require.NoError(t, conn.pushPermissionCatalogChanged(map[string]any{
		"options":        newOptions,
		"defaultOptions": newOptions,
		"defaultPreset":  "read-only",
	}))
	waitWorkspaceCondition(t, "catalog changed", func() bool {
		catalog := w.PermissionPresetCatalog()
		return len(catalog.Options) == 2 && catalog.DefaultPreset == "read-only"
	})
	catalog := w.PermissionPresetCatalog()
	require.False(t, catalog.Options[1].Available)
	require.ErrorIs(t, w.SetPermissionPreset(context.Background(), "sess-a", "locked"),
		ErrPermissionPresetUnavailable)

	// A disconnect clears the cache; reconnect refreshes catalog and current
	// state from the server.
	conn.close()
	waitWorkspaceCondition(t, "sideband detached", func() bool { return !w.SidebandActive() })
	require.Empty(t, w.PermissionPresetCatalog().Options)
	srv.setPermissionState("sess-a", "danger-full-access", "danger-full-access", "ask")
	srv.setPermissionOptions(defaultWSFakePermissionOptions(), "workspace-write")
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband reconnected with permissions", func() bool {
		state, ok := w.PermissionPresetState("sess-a")
		return w.SidebandActive() && ok && state.Current == "danger-full-access" &&
			len(w.PermissionPresetCatalog().Options) == 3
	})
	require.True(t, w.SidebandPermissionsAvailable())
}

func TestWorkspaceSidebandPermissionsAbsentFallsBack(t *testing.T) {
	features := map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	w := newSidebandStreamWorkspace(t)
	conn := connectWorkspaceSideband(t, w, srv)

	require.Contains(t, conn.initRequestedFeatures(), "permissions",
		"permissions is requested optionally even when absent")
	require.Contains(t, conn.subscribeChannels(), "permissions")
	require.False(t, w.SidebandPermissionsAvailable())
	require.False(t, w.SidebandFeatureAvailable("permissions"))
	require.False(t, w.Capabilities().PermissionPresets)
	obs := w.CapabilitySet().Get(capability.PermissionPresets)
	require.Equal(t, capability.Denied, obs.State)
	require.Equal(t, capability.SourceSideband, obs.Source)
	require.Empty(t, w.PermissionPresetCatalog().Options)
	require.ErrorIs(t, w.SetPermissionPreset(context.Background(), "sess", "read-only"),
		ErrPermissionPresetsUnavailable)

	// Existing streaming still works with the optional permissions feature
	// absent.
	seedSidebandSession(w, "sess")
	require.NoError(t, conn.pushStart("sess", "a1", 1))
	require.NoError(t, conn.pushChunk("sess", "a1", 2, 0, "text-delta", "still streams"))
	waitAssistantText(t, w, "sess", "still streams")
}

func TestWorkspaceSidebandPermissionsFailedSetKeepsState(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	srv.setPermissionState("sess-a", "workspace-write", "workspace-write", "ask")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-a"))
	connectWorkspaceSideband(t, w, srv)

	srv.permissionMu.Lock()
	srv.permissionSetErr = &wsFakeSidebandRPCError{
		Code:    -32003,
		Message: "Permission service unavailable",
	}
	srv.permissionMu.Unlock()
	err := w.SetPermissionPreset(context.Background(), "sess-a", "read-only")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Permission service unavailable")
	state, ok := w.PermissionPresetState("sess-a")
	require.True(t, ok)
	require.Equal(t, "workspace-write", state.Current,
		"a failed set must not change the cached current preset")
}

func TestWorkspaceSidebandApprovalMetadataEnrichesPendingRequest(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.pending = make(map[string]*pendingPermission)
	w.permissionTimeout = 5 * time.Second
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-1"))
	conn := connectWorkspaceSideband(t, w, srv)

	req := testPermissionRequest()
	req.SessionId = "sess-1"
	req.ToolCall.ToolCallId = "call_appr"
	response := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		resp, err := w.handlePermission(context.Background(), req)
		require.NoError(t, err)
		response <- resp
	}()

	event := waitWorkspaceEventOfType[pubsub.Event[permission.PermissionRequest]](t, w)
	require.Equal(t, "call_appr", event.Payload.ToolCallID)
	require.Empty(t, event.Payload.Reason)

	require.NoError(t, conn.pushApprovalRequest(map[string]any{
		"requestId":  "appr-1",
		"sessionId":  "sess-1",
		"toolName":   "bash",
		"callId":     "call_appr",
		"approvalId": "approval-uuid-1",
		"reason":     "writes outside the workspace",
		"displayReason": map[string]any{
			"en": "Writes outside the workspace",
			"zh": "写入工作区之外",
		},
		"options": []map[string]any{
			{"value": "allowed-once", "label": "Allow once"},
			{"value": "rejected", "label": "Reject"},
		},
	}))

	meta := waitWorkspaceEventOfType[ApprovalMetadata](t, w)
	require.Equal(t, "appr-1", meta.RequestID)
	require.Equal(t, "call_appr", meta.CallID)
	require.Equal(t, "approval-uuid-1", meta.ApprovalID)
	require.Equal(t, "bash", meta.ToolName)
	require.Equal(t, "writes outside the workspace", meta.Reason)
	require.Equal(t, "Writes outside the workspace", meta.DisplayReason)

	// Advisory metadata must not resolve the ACP request or produce a second
	// permission request event.
	select {
	case resp := <-response:
		t.Fatalf("approval metadata must not resolve the request, got %+v", resp)
	case <-time.After(50 * time.Millisecond):
	}
	w.mu.Lock()
	_, pending := w.pending["call_appr"]
	w.mu.Unlock()
	require.True(t, pending, "the ACP permission request must remain pending")

	// The actual decision is still owned by the ACP permission path.
	require.True(t, w.PermissionGrant(permission.PermissionRequest{ID: "call_appr"}))
	select {
	case resp := <-response:
		require.NotNil(t, resp.Outcome.Selected)
		require.Equal(t, acpsdk.PermissionOptionId("allow-once"), resp.Outcome.Selected.OptionId)
	case <-time.After(5 * time.Second):
		t.Fatal("handlePermission did not return after the ACP decision")
	}
	notification := waitWorkspaceEventOfType[pubsub.Event[permission.PermissionNotification]](t, w)
	require.True(t, notification.Payload.Granted)
}

func TestWorkspaceSidebandApprovalMetadataBeforeACPRequest(t *testing.T) {
	srv := startWSFakeSideband(t)
	w := newSidebandStreamWorkspace(t)
	w.pending = make(map[string]*pendingPermission)
	w.permissionTimeout = 5 * time.Second
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess-1"))
	conn := connectWorkspaceSideband(t, w, srv)

	require.NoError(t, conn.pushApprovalRequest(map[string]any{
		"requestId":  "appr-before",
		"sessionId":  "sess-1",
		"toolName":   "edit",
		"callId":     "call_before",
		"approvalId": "approval-before",
		"reason":     "edits outside workspace",
		"displayReason": map[string]any{
			"en": "Edits outside workspace",
		},
	}))
	meta := waitWorkspaceEventOfType[ApprovalMetadata](t, w)
	require.Equal(t, "call_before", meta.CallID)

	req := testPermissionRequest()
	req.SessionId = "sess-1"
	req.ToolCall.ToolCallId = "call_before"
	response := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		resp, err := w.handlePermission(context.Background(), req)
		require.NoError(t, err)
		response <- resp
	}()

	event := waitWorkspaceEventOfType[pubsub.Event[permission.PermissionRequest]](t, w)
	require.Equal(t, "edit", event.Payload.ToolName)
	require.Equal(t, "edits outside workspace", event.Payload.Reason)
	require.Equal(t, "Edits outside workspace", event.Payload.DisplayReason)
	require.Equal(t, "approval-before", event.Payload.ApprovalID)

	select {
	case resp := <-response:
		t.Fatalf("arriving metadata must not resolve the request: %+v", resp)
	case <-time.After(50 * time.Millisecond):
	}
	require.True(t, w.PermissionDeny(permission.PermissionRequest{ID: "call_before"}))
	select {
	case resp := <-response:
		require.NotNil(t, resp.Outcome.Selected)
		require.Equal(t, acpsdk.PermissionOptionId("reject-once"), resp.Outcome.Selected.OptionId)
	case <-time.After(5 * time.Second):
		t.Fatal("handlePermission did not return after the ACP decision")
	}
}

func waitWorkspaceEventOfType[T any](t *testing.T, w *ACPWorkspace) T {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-w.events:
			if msg, ok := raw.(T); ok {
				return msg
			}
		case <-deadline:
			var zero T
			t.Fatalf("timed out waiting for workspace event %T", zero)
			return zero
		}
	}
}
