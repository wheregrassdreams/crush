package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
)

// forkTestWorkspace builds a workspace with one loaded parent session and all
// state session/fork reads, without spawning an agent.
func forkTestWorkspace(t *testing.T, caps Capabilities, io *fakeSessionIO) *ACPWorkspace {
	t.Helper()

	w, _ := newHistoryTestWorkspace(t, caps, io)
	w.cwd = t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(w.cwd, "AGENTS.md"),
		[]byte("project rules for the fork"),
		0o644,
	))
	w.cfg = &config.Config{MCP: config.MCPs{
		"local": {
			Type:    config.MCPStdio,
			Command: "/bin/cat",
		},
	}}
	w.mcpSupport = MCPTransportSupport{Stdio: true}

	parent := session.Session{ID: "parent", Title: "Parent work", Cwd: w.cwd}
	parentMessages := []message.Message{
		{
			ID:        "msg-user",
			Role:      message.User,
			SessionID: parent.ID,
			CreatedAt: 100,
			Parts:     []message.ContentPart{message.TextContent{Text: "parent prompt"}},
		},
		{
			ID:        "msg-assistant",
			Role:      message.Assistant,
			SessionID: parent.ID,
			CreatedAt: 101,
			Parts:     []message.ContentPart{message.TextContent{Text: "parent answer"}},
		},
	}
	w.mu.Lock()
	w.sessions[parent.ID] = parent
	w.order = append(w.order, parent.ID)
	w.messages[parent.ID] = parentMessages
	w.loaded[parent.ID] = true
	w.mu.Unlock()
	return w
}

// TestACPWorkspaceForkSessionCoverage covers the whole workspace side of
// session/fork: the request fields, registration of the returned session,
// config options and modes, the local transcript copy, the update pump, and
// the CreatedEvent the UI listens for.
func TestACPWorkspaceForkSessionCoverage(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{
		forkResp: acpsdk.UnstableForkSessionResponse{
			SessionId:     "child",
			ConfigOptions: modelConfigOptions("model-b", "model-a", "model-b"),
			Modes: &acpsdk.SessionModeState{
				CurrentModeId: "code",
			},
		},
	}
	w := forkTestWorkspace(t, Capabilities{Fork: true, SystemPrompt: true}, io)
	require.True(t, w.CanForkSession())

	ctx := context.Background()
	forked, err := w.ForkSession(ctx, "parent")
	require.NoError(t, err)
	require.Equal(t, "child", forked.ID)
	require.Equal(t, "Parent work (fork)", forked.Title)
	require.Equal(t, w.cwd, forked.Cwd)

	// Request fields: the fork is a first-class session, so it gets the
	// same cwd, MCP servers, and append-only system prompt as session/new.
	require.Equal(t, 1, io.forkCalls)
	require.Equal(t, acpsdk.SessionId("parent"), io.forkReq.SessionId)
	require.Equal(t, w.cwd, io.forkReq.Cwd)
	require.Len(t, io.forkReq.McpServers, 1)
	require.NotNil(t, io.forkReq.McpServers[0].Stdio)
	require.Equal(t, "local", io.forkReq.McpServers[0].Stdio.Name)
	require.NotNil(t, io.forkReq.SystemPrompt)
	require.Equal(t, acpsdk.SystemPromptModeAppend, io.forkReq.SystemPrompt.Mode)
	require.Len(t, io.forkReq.SystemPrompt.Content, 1)
	require.Contains(t, io.forkReq.SystemPrompt.Content[0].Text.Text, "project rules for the fork")

	// The returned session is registered and listed.
	stored, err := w.GetSession(ctx, "child")
	require.NoError(t, err)
	require.Equal(t, "child", stored.ID)
	require.Equal(t, "Parent work (fork)", stored.Title)
	sessions, err := w.ListSessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	ids := make([]string, 0, len(sessions))
	for _, sess := range sessions {
		ids = append(ids, sess.ID)
	}
	require.Contains(t, ids, "child")

	// The response's config options and modes are applied to the fork.
	require.Equal(t, "model-b", currentOption(t, w, "child", "model"))
	w.mu.Lock()
	mode := w.modes["child"]
	w.mu.Unlock()
	require.Equal(t, "code", mode)

	// The parent transcript is copied for display and rewired to the new
	// session, because session/fork returns no transcript replay.
	messages, err := w.ListMessages(ctx, "child")
	require.NoError(t, err)
	require.Len(t, messages, 2)
	require.Equal(t, "parent prompt", messages[0].Content().Text)
	require.Equal(t, "parent answer", messages[1].Content().Text)
	for _, msg := range messages {
		require.Equal(t, "child", msg.SessionID)
	}

	// A pump watches the fork for live updates.
	require.Eventually(t, func() bool {
		return len(io.subscribedIDs()) == 1 && io.subscribedIDs()[0] == acpsdk.SessionId("child")
	}, time.Second, 10*time.Millisecond, "the fork must start an update pump")

	// The UI inserts the fork from the CreatedEvent.
	deadline := time.After(time.Second)
	for {
		select {
		case msg := <-w.events:
			event, ok := msg.(pubsub.Event[session.Session])
			if ok && event.Type == pubsub.CreatedEvent && event.Payload.ID == "child" {
				return
			}
		case <-deadline:
			t.Fatal("forking did not emit a CreatedEvent for the new session")
		}
	}
}

// TestACPWorkspaceForkSessionUnsupported covers the honest degradation DSH
// needs: no advertised capability means a typed error, never a protocol call.
func TestACPWorkspaceForkSessionUnsupported(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{}, io)

	require.False(t, w.CanForkSession())
	_, err := w.ForkSession(context.Background(), "parent")
	require.ErrorIs(t, err, ErrACPUnsupported)
	require.Zero(t, io.forkCalls, "an unadvertised method must never reach the agent")
}

// TestACPWorkspaceForkSessionUnknownParent pins that a stale session ID
// fails locally instead of asking the agent to fork nothing.
func TestACPWorkspaceForkSessionUnknownParent(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{}
	w, _ := newHistoryTestWorkspace(t, Capabilities{Fork: true}, io)

	_, err := w.ForkSession(context.Background(), "missing")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
	require.Zero(t, io.forkCalls)
}

// TestACPWorkspaceForkSessionWithoutSystemPromptSupport pins that context
// files are omitted rather than sent to an agent that did not advertise
// systemPrompt.
func TestACPWorkspaceForkSessionWithoutSystemPromptSupport(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{forkResp: acpsdk.UnstableForkSessionResponse{SessionId: "child"}}
	w := forkTestWorkspace(t, Capabilities{Fork: true}, io)

	_, err := w.ForkSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Nil(t, io.forkReq.SystemPrompt,
		"systemPrompt is only legal when the agent advertises it")
}

// TestACPWorkspaceForkSessionRejectsSourceID guards the source session: an
// agent that echoes the parent ID must not let the fork overwrite it.
func TestACPWorkspaceForkSessionRejectsSourceID(t *testing.T) {
	t.Parallel()

	io := &fakeSessionIO{forkResp: acpsdk.UnstableForkSessionResponse{SessionId: "parent"}}
	w := forkTestWorkspace(t, Capabilities{Fork: true}, io)

	_, err := w.ForkSession(context.Background(), "parent")
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "source session id")

	parent, err := w.GetSession(context.Background(), "parent")
	require.NoError(t, err)
	require.Equal(t, "Parent work", parent.Title, "the source session must be untouched")
}
