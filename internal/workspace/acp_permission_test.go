package workspace

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
)

func testPermissionOptions() []acpsdk.PermissionOption {
	return []acpsdk.PermissionOption{
		{OptionId: "allow-once", Name: "Allow once", Kind: acpsdk.PermissionOptionKindAllowOnce},
		{OptionId: "allow-always", Name: "Always allow", Kind: acpsdk.PermissionOptionKindAllowAlways},
		{OptionId: "reject-once", Name: "Deny", Kind: acpsdk.PermissionOptionKindRejectOnce},
	}
}

func testPermissionRequest() acpsdk.RequestPermissionRequest {
	oldText := "before\n"
	return acpsdk.RequestPermissionRequest{
		SessionId: "sess-1",
		Options:   testPermissionOptions(),
		ToolCall: acpsdk.ToolCallUpdate{
			ToolCallId: "call-1",
			Title:      acpsdk.PatchSet("Edit two files"),
			Kind:       acpsdk.PatchSet(acpsdk.ToolKindEdit),
			Locations:  acpsdk.PatchSet([]acpsdk.ToolCallLocation{{Path: "/work/one.go"}}),
			Content: acpsdk.PatchSet([]acpsdk.ToolCallContent{
				{Content: &acpsdk.ToolCallContentContent{
					Content: acpsdk.ContentBlock{Text: &acpsdk.ContentBlockText{Text: "Review these changes."}},
				}},
				{Diff: &acpsdk.ToolCallContentDiff{
					Path:    "/work/one.go",
					OldText: &oldText,
					NewText: "after\n",
				}},
				{Diff: &acpsdk.ToolCallContentDiff{
					Path:    "/work/two.go",
					NewText: "new file\n",
				}},
				{Terminal: &acpsdk.ToolCallContentTerminal{TerminalId: "term-1"}},
			}),
		},
	}
}

// TestACPPermissionRequestPreservesReviewData verifies that handlePermission
// no longer throws away the agent's options or the tool-call content.
func TestACPPermissionRequestPreservesReviewData(t *testing.T) {
	t.Parallel()

	perm := acpPermissionRequest("call-1", testPermissionRequest())

	require.Equal(t, "call-1", perm.ID)
	require.Equal(t, "sess-1", perm.SessionID)
	require.Equal(t, "Edit two files", perm.ToolName)
	require.Equal(t, "/work/one.go", perm.Path)
	require.Equal(t, []permission.PermissionOption{
		{ID: "allow-once", Name: "Allow once", Kind: permission.OptionKindAllowOnce},
		{ID: "allow-always", Name: "Always allow", Kind: permission.OptionKindAllowAlways},
		{ID: "reject-once", Name: "Deny", Kind: permission.OptionKindRejectOnce},
	}, perm.Options)

	require.NotNil(t, perm.ToolCall)
	require.Equal(t, "edit", perm.ToolCall.Kind)
	require.Len(t, perm.ToolCall.Content, 4)

	require.Equal(t, permission.ToolCallContentText, perm.ToolCall.Content[0].Type)
	require.Equal(t, "Review these changes.", perm.ToolCall.Content[0].Text)

	require.Equal(t, permission.ToolCallContentDiff, perm.ToolCall.Content[1].Type)
	require.Equal(t, "/work/one.go", perm.ToolCall.Content[1].Diff.Path)
	require.Equal(t, "before\n", perm.ToolCall.Content[1].Diff.OldText)
	require.Equal(t, "after\n", perm.ToolCall.Content[1].Diff.NewText)
	require.Empty(t, perm.ToolCall.Content[2].Diff.OldText, "a new file has no old text")

	require.Equal(t, permission.ToolCallContentTerminal, perm.ToolCall.Content[3].Type)
	require.Equal(t, "term-1", perm.ToolCall.Content[3].TerminalID)
}

func TestACPOptionForDecision(t *testing.T) {
	t.Parallel()

	options := testPermissionOptions()
	tests := []struct {
		name       string
		options    []acpsdk.PermissionOption
		allow      bool
		persistent bool
		want       acpsdk.PermissionOptionId
	}{
		{"allow once", options, true, false, "allow-once"},
		{"allow persistent", options, true, true, "allow-always"},
		{"deny once", options, false, false, "reject-once"},
		{"deny persistent without always", options, false, true, "reject-once"},
		{"no options", nil, true, false, ""},
		{
			name: "kind string fallback",
			options: []acpsdk.PermissionOption{
				{OptionId: "custom-allow", Name: "Accept", Kind: "custom_allow"},
				{OptionId: "custom-deny", Name: "Reject", Kind: "custom_reject"},
			},
			allow: true,
			want:  "custom-allow",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, acpOptionForDecision(tc.options, tc.allow, tc.persistent))
		})
	}
}

// newPermissionTestWorkspace builds just enough workspace to exercise the
// permission round trip without starting an agent subprocess.
func newPermissionTestWorkspace() *ACPWorkspace {
	w := &ACPWorkspace{
		pending:           map[string]*pendingPermission{},
		events:            make(chan tea.Msg, 16),
		permissionTimeout: 5 * time.Second,
	}
	w.ctx = context.Background()
	return w
}

func nextPermissionEvent(t *testing.T, w *ACPWorkspace) tea.Msg {
	t.Helper()
	select {
	case msg := <-w.events:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a permission event")
		return nil
	}
}

// TestACPWorkspacePermissionSendsExactOption verifies that selecting an
// agent-advertised option puts that exact ID on the wire, and that an
// unknown ID does not resolve the request.
func TestACPWorkspacePermissionSendsExactOption(t *testing.T) {
	t.Parallel()

	w := newPermissionTestWorkspace()
	req := testPermissionRequest()

	response := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		resp, _ := w.handlePermission(context.Background(), req)
		response <- resp
	}()

	event, ok := nextPermissionEvent(t, w).(pubsub.Event[permission.PermissionRequest])
	require.True(t, ok, "the first event must carry the permission request")
	perm := event.Payload

	require.False(t, w.PermissionSelectOption(perm, "not-an-option"),
		"an unadvertised option must not resolve the request")

	require.True(t, w.PermissionSelectOption(perm, "allow-always"))

	select {
	case resp := <-response:
		require.NotNil(t, resp.Outcome.Selected)
		require.Equal(t, acpsdk.PermissionOptionId("allow-always"), resp.Outcome.Selected.OptionId)
	case <-time.After(5 * time.Second):
		t.Fatal("handlePermission did not return after the option was selected")
	}

	notification, ok := nextPermissionEvent(t, w).(pubsub.Event[permission.PermissionNotification])
	require.True(t, ok, "the second event must carry the resolution")
	require.True(t, notification.Payload.Granted)
	require.False(t, notification.Payload.Denied)
}

// TestACPWorkspacePermissionFallbackSelectsOption verifies that the binary
// fallback still resolves an option-advertising agent by kind.
func TestACPWorkspacePermissionFallbackSelectsOption(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		grant       func(*ACPWorkspace, permission.PermissionRequest) bool
		wantOption  acpsdk.PermissionOptionId
		wantGranted bool
	}{
		{
			name:        "grant",
			grant:       (*ACPWorkspace).PermissionGrant,
			wantOption:  "allow-once",
			wantGranted: true,
		},
		{
			name:        "persistent grant",
			grant:       (*ACPWorkspace).PermissionGrantPersistent,
			wantOption:  "allow-always",
			wantGranted: true,
		},
		{
			name:       "deny",
			grant:      (*ACPWorkspace).PermissionDeny,
			wantOption: "reject-once",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newPermissionTestWorkspace()
			response := make(chan acpsdk.RequestPermissionResponse, 1)
			go func() {
				resp, _ := w.handlePermission(context.Background(), testPermissionRequest())
				response <- resp
			}()

			event, ok := nextPermissionEvent(t, w).(pubsub.Event[permission.PermissionRequest])
			require.True(t, ok)
			require.True(t, tc.grant(w, event.Payload))

			resp := <-response
			require.NotNil(t, resp.Outcome.Selected)
			require.Equal(t, tc.wantOption, resp.Outcome.Selected.OptionId)

			notification, ok := nextPermissionEvent(t, w).(pubsub.Event[permission.PermissionNotification])
			require.True(t, ok)
			require.Equal(t, tc.wantGranted, notification.Payload.Granted)
		})
	}
}

// TestACPWorkspacePermissionWithoutOptionsFallsBack verifies that an agent
// which advertises no options still resolves through the binary path.
func TestACPWorkspacePermissionWithoutOptionsFallsBack(t *testing.T) {
	t.Parallel()

	w := newPermissionTestWorkspace()
	req := testPermissionRequest()
	req.Options = nil

	response := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		resp, _ := w.handlePermission(context.Background(), req)
		response <- resp
	}()

	event, ok := nextPermissionEvent(t, w).(pubsub.Event[permission.PermissionRequest])
	require.True(t, ok)
	require.Empty(t, event.Payload.Options)
	require.True(t, w.PermissionGrant(event.Payload))

	resp := <-response
	require.NotNil(t, resp.Outcome.Selected)
	require.Empty(t, resp.Outcome.Selected.OptionId,
		"an agent with no options has no ID to send")
}
