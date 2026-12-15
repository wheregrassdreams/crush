package workspace

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
)

func markSidebandSessionLoaded(w *ACPWorkspace, sessionID string) {
	w.mu.Lock()
	if w.sessions == nil {
		w.sessions = make(map[string]session.Session)
	}
	if w.loaded == nil {
		w.loaded = make(map[string]bool)
	}
	w.sessions[sessionID] = session.Session{ID: sessionID}
	w.loaded[sessionID] = true
	w.mu.Unlock()
}

func commandNames(cmds []AgentCommand) []string {
	names := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		names = append(names, cmd.Name)
	}
	return names
}

func waitHostCommands(t *testing.T, w *ACPWorkspace, sessionID string, cond func([]AgentCommand) bool) []AgentCommand {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cmds := w.Commands(sessionID)
		if cond(cmds) {
			return cmds
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for commands on %s, have %+v", sessionID, w.Commands(sessionID))
	return nil
}

func TestWorkspaceSidebandCommandsDiscoveryMergeChangedAndReconnect(t *testing.T) {
	srv := startWSFakeSideband(t)
	srv.setCommands("sess", []map[string]any{
		{
			"name":        "compact",
			"description": "Compact the conversation",
			"input":       map[string]any{"hint": "[instructions]"},
		},
		{
			"name":        "permission",
			"description": "Switch the permission preset",
			"inputHint":   "<preset>",
		},
	})
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	conn := connectWorkspaceSideband(t, w, srv)

	require.Contains(t, conn.initRequestedFeatures(), sidebandCommandsFeature)
	require.Contains(t, conn.subscribeChannels(), sidebandCommandsChannel)
	require.True(t, w.SidebandCommandsAvailable())

	got := waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		return len(cmds) == 2
	})
	require.Equal(t, []AgentCommand{
		{Name: "compact", Description: "Compact the conversation", Hint: "[instructions]"},
		{Name: "permission", Description: "Switch the permission preset", Hint: "<preset>"},
	}, got)
	require.Equal(t, got, w.SidebandCommands("sess"))

	// ACP available_commands_update merges with the sideband list without
	// duplicating names; the sideband descriptor wins in place.
	w.applyAvailableCommands("sess", []acpsdk.AvailableCommand{
		{Name: "review", Description: "Review the current diff"},
		{Name: "compact", Description: "ACP compact"},
	}, true)
	got = waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		return len(cmds) == 3
	})
	require.Equal(t, []string{"review", "compact", "permission"}, commandNames(got))
	require.Equal(t, AgentCommand{
		Name:        "compact",
		Description: "Compact the conversation",
		Hint:        "[instructions]",
	}, got[1])

	// commands/changed refreshes the cache for loaded sessions and emits an
	// update so the palette re-reads the merged list.
	srv.setCommands("sess", []map[string]any{
		{
			"name":        "compact",
			"description": "Compact with fresh metadata",
			"inputHint":   "<instructions>",
		},
		{
			"name":        "plan",
			"description": "Enter plan mode",
		},
	})
	require.NoError(t, conn.pushCommandsChanged())
	got = waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		return len(cmds) == 3 && cmds[2].Name == "plan"
	})
	require.Equal(t, []string{"review", "compact", "plan"}, commandNames(got))
	require.Equal(t, "Compact with fresh metadata", got[1].Description)
	require.Equal(t, "<instructions>", got[1].Hint)

	// Disconnecting clears sideband-only commands (ACP commands remain), and
	// reconnect refetches the list for loaded sessions.
	conn.close()
	waitWorkspaceCondition(t, "sideband commands cleared on disconnect", func() bool {
		cmds := w.Commands("sess")
		return len(w.SidebandCommands("sess")) == 0 &&
			len(cmds) == 2 && cmds[0].Name == "review" && cmds[1].Name == "compact"
	})
	require.Equal(t, "ACP compact", w.Commands("sess")[1].Description,
		"the ACP fallback descriptor remains when the sideband is gone")

	srv.setCommands("sess", []map[string]any{
		{"name": "goal", "description": "Manage goals"},
	})
	conn2 := srv.waitConn(t)
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband active after reconnect", func() bool {
		return w.SidebandActive()
	})
	require.Contains(t, conn2.subscribeChannels(), sidebandCommandsChannel)
	got = waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		for _, cmd := range cmds {
			if cmd.Name == "goal" {
				return true
			}
		}
		return false
	})
	require.Contains(t, commandNames(got), "review")
	require.Contains(t, commandNames(got), "goal")
	require.NotContains(t, commandNames(got), "plan")
}

func TestWorkspaceSidebandCommandsRefreshesWhenSessionLoads(t *testing.T) {
	srv := startWSFakeSideband(t)
	srv.setCommands("sess", []map[string]any{
		{"name": "compact", "description": "Compact the conversation"},
	})
	w := newSidebandStreamWorkspace(t)
	// Connecting before the session is loaded does not list its commands yet.
	_ = connectWorkspaceSideband(t, w, srv)
	require.Empty(t, w.SidebandCommands("sess"))
	select {
	case sessionID := <-srv.commandLists:
		t.Fatalf("commands.list unexpectedly called for unloaded session %q", sessionID)
	case <-time.After(100 * time.Millisecond):
	}

	markSidebandSessionLoaded(w, "sess")
	require.NoError(t, w.SetCurrentSession(context.Background(), "sess"))
	require.Equal(t, "sess", srv.waitCommandList(t))
	got := waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		return len(cmds) == 1 && cmds[0].Name == "compact"
	})
	require.Equal(t, "Compact the conversation", got[0].Description)
}

func TestWorkspaceSidebandCommandExecutionResultsAndErrors(t *testing.T) {
	srv := startWSFakeSideband(t)
	srv.setCommands("sess", []map[string]any{
		{"name": "permission", "description": "Switch preset"},
	})
	srv.setCommandExecute(func(sessionID, line string) (map[string]any, *wsFakeSidebandRPCError) {
		switch line {
		case "/permission workspace-write":
			return map[string]any{
				"matched":   true,
				"commandId": "cmd-1",
				"result":    map[string]any{"kind": "success", "text": "preset workspace-write"},
			}, nil
		case "/permission broken":
			return map[string]any{
				"matched":   true,
				"commandId": "cmd-2",
				"result":    map[string]any{"kind": "error", "text": "unknown preset"},
			}, nil
		case "/unmatched":
			return map[string]any{"matched": false}, nil
		default:
			return nil, &wsFakeSidebandRPCError{
				Code:    sideband.CodeInternalError,
				Message: "handler threw",
				Data:    json.RawMessage(`{"code":"COMMAND_FAILED"}`),
			}
		}
	})
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	_ = connectWorkspaceSideband(t, w, srv)
	waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool { return len(cmds) == 1 })

	host, ok := any(w).(SidebandCommandHost)
	require.True(t, ok, "ACPWorkspace must advertise the sideband command host")

	result, err := host.ExecuteCommand(context.Background(), "sess", "/permission workspace-write")
	require.NoError(t, err)
	require.Equal(t, CommandResult{
		Matched:   true,
		CommandID: "cmd-1",
		Kind:      "success",
		Text:      "preset workspace-write",
	}, result)
	req := srv.waitCommandExecute(t)
	require.Equal(t, "sess", req.SessionID)
	require.Equal(t, "/permission workspace-write", req.Line)

	result, err = host.ExecuteCommand(context.Background(), "sess", "/permission broken")
	require.NoError(t, err)
	require.Equal(t, CommandResult{Matched: true, CommandID: "cmd-2", Kind: "error", Text: "unknown preset"}, result)

	result, err = host.ExecuteCommand(context.Background(), "sess", "/unmatched")
	require.NoError(t, err)
	require.False(t, result.Matched)

	_, err = host.ExecuteCommand(context.Background(), "sess", "/throws")
	require.Error(t, err)
	var rpcErr *sideband.RPCError
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, sideband.CodeInternalError, rpcErr.Code)
	require.Contains(t, err.Error(), "handler threw")
}

func TestWorkspaceSidebandCommandsOptionalOnOlderServers(t *testing.T) {
	features := map[string]any{
		"streaming":      map[string]any{"version": 1, "state": "ready", "methods": []string{"assistant/stream"}},
		"session-events": map[string]any{"version": 1, "state": "ready", "methods": []string{"session/event"}},
	}
	srv := startWSFakeSidebandWithFeatures(t, features)
	srv.strictChannels = true
	useWSFakeSidebandDiscovery(t, srv)
	w := newSidebandStreamWorkspace(t)
	markSidebandSessionLoaded(w, "sess")
	w.startSideband()

	conn1 := srv.waitConn(t)
	conn2 := srv.waitConn(t)
	_ = conn1
	conn2.waitSubscribed(t)
	waitWorkspaceCondition(t, "sideband active with fallback channels", func() bool {
		return w.SidebandActive()
	})
	require.Contains(t, conn2.initRequestedFeatures(), sidebandCommandsFeature,
		"commands is requested but stays optional")
	require.ElementsMatch(t, []string{"stream", "session"}, conn2.subscribeChannels(),
		"unsupported optional channels are dropped on an older server")
	require.False(t, w.SidebandCommandsAvailable())
	require.Empty(t, w.SidebandCommands("sess"))

	// ACP commands continue to work when the sideband has no commands feature.
	w.applyAvailableCommands("sess", []acpsdk.AvailableCommand{
		{Name: "review", Description: "Review the current diff"},
	}, true)
	got := waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool {
		return len(cmds) == 1 && cmds[0].Name == "review"
	})
	require.Equal(t, "Review the current diff", got[0].Description)

	host, ok := any(w).(SidebandCommandHost)
	require.True(t, ok)
	_, err := host.ExecuteCommand(context.Background(), "sess", "/compact")
	require.Error(t, err)
}

func TestWorkspaceSidebandCommandSlowExecutionHonorsCallerDeadline(t *testing.T) {
	srv := startWSFakeSideband(t)
	srv.setCommands("sess", []map[string]any{
		{"name": "compact", "description": "Compact the conversation"},
	})
	srv.setCommandExecute(func(sessionID, line string) (map[string]any, *wsFakeSidebandRPCError) {
		time.Sleep(120 * time.Millisecond)
		return map[string]any{
			"matched":   true,
			"commandId": "cmd-slow",
			"result":    map[string]any{"kind": "success", "text": "compacted"},
		}, nil
	})
	w := newSidebandStreamWorkspace(t)
	w.sidebandRequestTimeout = 50 * time.Millisecond
	markSidebandSessionLoaded(w, "sess")
	_ = connectWorkspaceSideband(t, w, srv)
	waitHostCommands(t, w, "sess", func(cmds []AgentCommand) bool { return len(cmds) == 1 })

	host, ok := any(w).(SidebandCommandHost)
	require.True(t, ok)

	// The command completes after the client's RequestTimeout default but
	// within the caller's longer deadline, mimicking a long /compact.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	result, err := host.ExecuteCommand(ctx, "sess", "/compact")
	require.NoError(t, err)
	require.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
	require.Equal(t, CommandResult{
		Matched:   true,
		CommandID: "cmd-slow",
		Kind:      "success",
		Text:      "compacted",
	}, result)
	require.Equal(t, "/compact", srv.waitCommandExecute(t).Line)

	// A caller with no deadline still gets the default RequestTimeout bound
	// and a clearly wrapped timeout error.
	_, err = host.ExecuteCommand(context.Background(), "sess", "/compact")
	require.ErrorIs(t, err, sideband.ErrRequestTimeout)
	require.Contains(t, err.Error(), "sideband commands.execute")
}
