package workspace

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
)

// collectTexts drains workspace events in the background and records every
// streamed assistant message, answering permission requests as the modal
// would.
func collectTexts(ctx context.Context, w *ACPWorkspace) *textLog {
	log := &textLog{done: make(chan struct{})}
	go func() {
		defer close(log.done)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-w.events:
				switch ev := msg.(type) {
				case pubsub.Event[permission.PermissionRequest]:
					go w.PermissionGrant(ev.Payload)
				case pubsub.Event[message.Message]:
					if ev.Payload.Role != message.Assistant {
						continue
					}
					if text := ev.Payload.Content().Text; text != "" {
						log.set(text)
					}
				}
			}
		}
	}()
	return log
}

// textLog keeps the latest streamed assistant text under a lock.
type textLog struct {
	mu   sync.Mutex
	last string
	done chan struct{}
}

func (l *textLog) set(text string) {
	l.mu.Lock()
	l.last = text
	l.mu.Unlock()
}

func (l *textLog) latest() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// waitFor polls the log until the latest text contains want.
func (l *textLog) waitFor(t *testing.T, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(strings.ToLower(l.latest()), strings.ToLower(want)) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q; saw %q", want, l.latest())
}

// TestACPWorkspaceEchoAgent exercises the whole ACP workspace path against a
// real agent subprocess: handshake, session creation, prompt, streamed
// updates, tool calls, the permission round trip and model switching. It is
// skipped unless ACP_ECHO_AGENT points at an ACP agent binary.
func TestACPWorkspaceEchoAgent(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	var args []string
	if raw := os.Getenv("ACP_AGENT_ARGS"); raw != "" {
		args = strings.Fields(raw)
	}
	firstModel := envOrTest("ACP_FIRST_MODEL", "zcode/GLM-5.3-Flash")
	secondModel := envOrTest("ACP_SECOND_MODEL", "zcode/GLM-5.3")

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	w, err := NewACPWorkspace(ctx, agent, args, nil)
	if err != nil {
		t.Fatalf("NewACPWorkspace: %v", err)
	}
	defer w.Shutdown()

	sess, err := w.CreateSession(ctx, "acp test")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.ID == "" {
		t.Fatal("CreateSession returned an empty ID")
	}
	if got := w.WorkingDir(); got == "" {
		t.Fatal("WorkingDir is empty")
	}
	if err := w.SetCurrentSession(ctx, sess.ID); err != nil {
		t.Fatalf("SetCurrentSession: %v", err)
	}

	log := collectTexts(ctx, w)

	if err := w.AgentRun(ctx, sess.ID, "tool: say pineapple"); err != nil {
		t.Fatalf("AgentRun: %v", err)
	}
	log.waitFor(t, "pineapple", 90*time.Second)
	log.waitFor(t, "model="+firstModel, 90*time.Second)
	assertToolCalls(t, ctx, w, sess.ID)

	waitIdle(t, w, sess.ID)

	if err := w.UpdatePreferredModel(config.ScopeGlobal, config.SelectedModelTypeLarge, config.SelectedModel{
		Provider: "acp",
		Model:    secondModel,
	}); err != nil {
		t.Fatalf("UpdatePreferredModel: %v", err)
	}
	if got := w.AgentModel().ModelCfg.Model; got != secondModel {
		t.Fatalf("AgentModel after switch = %q, want %q", got, secondModel)
	}

	if err := w.AgentRun(ctx, sess.ID, "say pineapple again"); err != nil {
		t.Fatalf("second AgentRun: %v", err)
	}
	log.waitFor(t, "model="+secondModel, 90*time.Second)

	// Mode switching rides the same agent-advertised state.
	waitIdle(t, w, sess.ID)
	w.PermissionSetMode(permission.PermissionModeNormal)
	if err := w.AgentRun(ctx, sess.ID, "say pineapple in mode"); err != nil {
		t.Fatalf("third AgentRun: %v", err)
	}
	log.waitFor(t, "[mode=ask]", 90*time.Second)

	waitIdle(t, w, sess.ID)
	w.PermissionSetMode(permission.PermissionModeYolo)
	if err := w.AgentRun(ctx, sess.ID, "say pineapple in code mode"); err != nil {
		t.Fatalf("fourth AgentRun: %v", err)
	}
	log.waitFor(t, "[mode=code]", 90*time.Second)

	// Simulate an app restart: forget the local cache and resume the
	// session from the agent through session/load.
	w.mu.Lock()
	delete(w.sessions, sess.ID)
	delete(w.messages, sess.ID)
	delete(w.loaded, sess.ID)
	delete(w.replay, sess.ID)
	w.mu.Unlock()

	sessions, err := w.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	found := false
	for _, s := range sessions {
		if s.ID == sess.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("agent did not list resumed session %s", sess.ID)
	}
	if _, err := w.GetSession(ctx, sess.ID); err != nil {
		t.Fatalf("GetSession: %v", err)
	}

	var replayed []message.Message
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		replayed, _ = w.ListMessages(ctx, sess.ID)
		if replayHas(t, replayed, "pineapple") && replayHas(t, replayed, "[model=") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("session replay did not restore the transcript; got %d messages", len(replayed))
}

// replayHas reports whether any replayed message contains want.
func replayHas(t *testing.T, msgs []message.Message, want string) bool {
	t.Helper()
	for _, m := range msgs {
		for _, part := range m.Parts {
			if tc, ok := part.(message.TextContent); ok && strings.Contains(strings.ToLower(tc.Text), strings.ToLower(want)) {
				return true
			}
		}
	}
	return false
}

// waitIdle blocks until the agent finished the current turn, so a new prompt
// does not cancel the previous one mid-stream.
func waitIdle(t *testing.T, w *ACPWorkspace, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if !w.AgentIsSessionBusy(sessionID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("session %s never went idle", sessionID)
}

func envOrTest(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// assertToolCalls checks that ACP tool calls became message parts.
func assertToolCalls(t *testing.T, ctx context.Context, w *ACPWorkspace, sessionID string) {
	t.Helper()
	msgs, err := w.ListMessages(ctx, sessionID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	tools := 0
	for _, m := range msgs {
		for _, part := range m.Parts {
			if _, ok := part.(message.ToolCall); ok {
				tools++
			}
		}
	}
	if tools == 0 {
		t.Fatal("no tool calls were synthesized from session updates")
	}
}

// TestACPWorkspaceCancel verifies that cancel reaches the agent and the turn
// ends with the cancelled stop reason instead of hanging.
func TestACPWorkspaceCancel(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	// Pace the stream so there is time to cancel mid-turn.
	t.Setenv("ACP_MOCK_CHUNK_DELAY_MS", "200")

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	if err != nil {
		t.Fatalf("NewACPWorkspace: %v", err)
	}
	defer w.Shutdown()

	sess, err := w.CreateSession(ctx, "cancel")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := w.SetCurrentSession(ctx, sess.ID); err != nil {
		t.Fatalf("SetCurrentSession: %v", err)
	}

	log := collectTexts(ctx, w)
	if err := w.AgentRun(ctx, sess.ID, "stream slowly"); err != nil {
		t.Fatalf("AgentRun: %v", err)
	}

	start := time.Now()
	for log.latest() == "" && time.Since(start) < 60*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	if log.latest() == "" {
		t.Fatal("agent streamed nothing before the cancel")
	}

	w.AgentCancel(sess.ID)
	waitIdle(t, w, sess.ID)

	w.mu.Lock()
	stop := w.lastStop[sess.ID]
	w.mu.Unlock()
	if stop != "cancelled" {
		t.Fatalf("stop reason = %q, want cancelled", stop)
	}
}

// TestACPWorkspacePermissionTimeout verifies that an unanswered permission
// request is denied instead of blocking the turn forever.
func TestACPWorkspacePermissionTimeout(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}
	t.Setenv("ACP_PERMISSION_TIMEOUT_SECONDS", "2")

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	w, err := NewACPWorkspace(ctx, agent, nil, nil)
	if err != nil {
		t.Fatalf("NewACPWorkspace: %v", err)
	}
	defer w.Shutdown()

	sess, err := w.CreateSession(ctx, "timeout")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// No event collector: nothing answers the permission request.
	if err := w.AgentRun(ctx, sess.ID, "tool: never answered"); err != nil {
		t.Fatalf("AgentRun: %v", err)
	}
	waitIdle(t, w, sess.ID)

	msgs, err := w.ListMessages(ctx, sess.ID)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if !replayHas(t, msgs, "permission denied") {
		t.Fatalf("turn did not recover from the unanswered permission; got %d messages", len(msgs))
	}
}
