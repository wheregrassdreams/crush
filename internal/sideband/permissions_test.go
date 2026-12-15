package sideband

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestClientPermissionsMethodsAndNotifications(t *testing.T) {
	features := defaultFakeFeatures()
	features["permissions"] = Feature{
		Version: 1,
		State:   "ready",
		Methods: []string{
			"permissions.catalog",
			"permissions.current",
			"permissions.set",
			"permissions/catalog-changed",
			"permissions/changed",
			"approval/request",
		},
		Services:          []string{"permissionPresets", "approval"},
		ServicesAvailable: true,
	}

	var mu sync.Mutex
	var calls []struct {
		method string
		params map[string]any
	}
	srv := newFakeServer(t, "unix", fakeServerConfig{
		features: features,
		callHandler: func(method string, params json.RawMessage) (any, *RPCError) {
			var decoded map[string]any
			_ = json.Unmarshal(params, &decoded)
			mu.Lock()
			calls = append(calls, struct {
				method string
				params map[string]any
			}{method: method, params: decoded})
			mu.Unlock()
			switch method {
			case "permissions.catalog":
				result := map[string]any{
					"options": []map[string]any{
						{"value": "read-only", "name": "read-only", "description": "Read only"},
						{"value": "workspace-write", "name": "workspace-write", "description": "Write in workspace"},
						{"value": "locked", "name": "locked", "available": false},
					},
					"defaultOptions": []map[string]any{
						{"value": "read-only", "name": "read-only"},
					},
					"defaultPreset": "workspace-write",
				}
				if sessionID, _ := decoded["sessionId"].(string); sessionID != "" {
					result["current"] = "workspace-write"
				}
				return result, nil
			case "permissions.current":
				return map[string]any{
					"sessionId": decoded["sessionId"],
					"current":   "workspace-write",
					"option": map[string]any{
						"value": "workspace-write", "name": "workspace-write", "description": "Write in workspace",
					},
					"sandbox":  "workspace-write",
					"approval": "ask",
				}, nil
			case "permissions.set":
				return map[string]any{
					"sessionId": decoded["sessionId"],
					"current":   decoded["preset"],
					"option": map[string]any{
						"value": decoded["preset"], "name": decoded["preset"],
					},
					"sandbox":  decoded["preset"],
					"approval": "ask",
				}, nil
			default:
				return nil, &RPCError{Code: CodeMethodNotFound, Message: "Method not found: " + method}
			}
		},
	})

	catalogChanged := make(chan PermissionCatalogChangedNotification, 1)
	permissionChanged := make(chan PermissionChangedNotification, 1)
	approvalSeen := make(chan ApprovalRequestNotification, 1)
	client, err := Connect(context.Background(), Options{
		DiscoveryFile:     srv.discoveryPath,
		RequestedFeatures: []string{"streaming", "session-events", "permissions"},
		RequiredFeatures:  []string{"streaming", "session-events"},
		Channels:          []string{"stream", "session", "permissions"},
		OnPermissionCatalogChanged: func(n PermissionCatalogChangedNotification) {
			catalogChanged <- n
		},
		OnPermissionChanged: func(n PermissionChangedNotification) {
			permissionChanged <- n
		},
		OnApprovalRequest: func(n ApprovalRequestNotification) {
			approvalSeen <- n
		},
	})
	require.NoError(t, err)
	defer client.Close()
	conn := srv.waitConn(t)
	conn.waitSubscribed(t)

	catalog, err := client.PermissionsCatalog(context.Background(), "sess-a")
	require.NoError(t, err)
	require.Len(t, catalog.Options, 3)
	require.Equal(t, "workspace-write", catalog.DefaultPreset)
	require.Equal(t, "workspace-write", catalog.Current)
	require.True(t, catalog.Options[0].Selectable())
	require.False(t, catalog.Options[2].Selectable())

	current, err := client.PermissionsCurrent(context.Background(), "sess-a")
	require.NoError(t, err)
	require.Equal(t, "sess-a", current.SessionID)
	require.Equal(t, "workspace-write", current.Current)
	require.NotNil(t, current.Option)
	require.Equal(t, "read-only", func() string {
		state, err := client.PermissionsSet(context.Background(), "sess-a", "read-only")
		require.NoError(t, err)
		require.Equal(t, "read-only", state.Current)
		require.Equal(t, "read-only", state.Sandbox)
		return state.Option.Value
	}())

	mu.Lock()
	require.Len(t, calls, 3)
	require.Equal(t, "permissions.catalog", calls[0].method)
	require.Equal(t, "sess-a", calls[0].params["sessionId"])
	require.Equal(t, "permissions.current", calls[1].method)
	require.Equal(t, "sess-a", calls[1].params["sessionId"])
	require.Equal(t, "permissions.set", calls[2].method)
	require.Equal(t, "sess-a", calls[2].params["sessionId"])
	require.Equal(t, "read-only", calls[2].params["preset"])
	mu.Unlock()

	require.NoError(t, conn.push("permissions/catalog-changed", map[string]any{
		"catalog": map[string]any{
			"options":       []map[string]any{{"value": "read-only", "name": "read-only"}},
			"defaultPreset": "read-only",
		},
	}))
	select {
	case n := <-catalogChanged:
		require.Len(t, n.Catalog.Options, 1)
		require.Equal(t, "read-only", n.Catalog.DefaultPreset)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for permissions/catalog-changed")
	}

	require.NoError(t, conn.push("permissions/changed", map[string]any{
		"sessionId": "sess-a",
		"seq":       31,
		"current":   "read-only",
		"sandbox":   "read-only",
		"approval":  "ask",
	}))
	select {
	case n := <-permissionChanged:
		require.Equal(t, "sess-a", n.SessionID)
		require.Equal(t, int64(31), n.Seq)
		require.Equal(t, "read-only", n.Current)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for permissions/changed")
	}

	require.NoError(t, conn.push("approval/request", map[string]any{
		"requestId":  "appr-1",
		"sessionId":  "sess-a",
		"toolName":   "bash",
		"callId":     "call_1",
		"approvalId": "approval-1",
		"reason":     "writes outside the workspace",
		"displayReason": map[string]any{
			"en": "Writes outside the workspace",
			"zh": "写入工作区之外",
		},
	}))
	select {
	case n := <-approvalSeen:
		require.Equal(t, "appr-1", n.RequestID)
		require.Equal(t, "call_1", n.CallID)
		require.Equal(t, "approval-1", n.ApprovalID)
		require.Equal(t, "Writes outside the workspace", n.DisplayReasonText())
		require.Equal(t, "writes outside the workspace", n.Reason)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval/request")
	}
}

func TestDecodeDisplayReason(t *testing.T) {
	t.Parallel()
	require.Equal(t, "", DecodeDisplayReason(nil))
	require.Equal(t, "plain", DecodeDisplayReason(json.RawMessage(`"plain"`)))
	require.Equal(t, "English", DecodeDisplayReason(json.RawMessage(`{"zh":"中文","en":"English"}`)))
	require.Equal(t, "á", DecodeDisplayReason(json.RawMessage(`{"zz":"á"}`)))
	require.Equal(t, "", DecodeDisplayReason(json.RawMessage(`[1,2]`)))
}
