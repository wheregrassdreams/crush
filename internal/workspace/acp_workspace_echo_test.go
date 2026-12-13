package workspace

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
)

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

// TestACPWorkspaceEchoAgent exercises the whole ACP workspace path against a
// real agent subprocess: handshake, session creation, prompt, streamed
// updates and message synthesis. It is skipped unless ACP_ECHO_AGENT points
// at an ACP agent binary, so the normal test suite stays hermetic.
func TestACPWorkspaceEchoAgent(t *testing.T) {
	agent := os.Getenv("ACP_ECHO_AGENT")
	if agent == "" {
		t.Skip("set ACP_ECHO_AGENT to an ACP agent binary to run this test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	var args []string
	if raw := os.Getenv("ACP_AGENT_ARGS"); raw != "" {
		args = strings.Fields(raw)
	}
	expect := os.Getenv("ACP_EXPECT")
	if expect == "" {
		expect = "successfully updated"
	}

	w, err := NewACPWorkspace(ctx, agent, args, nil)
	if err != nil {
		t.Fatalf("NewACPWorkspace: %v", err)
	}
	defer w.Shutdown()

	sess, err := w.CreateSession(ctx, "echo")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.ID == "" {
		t.Fatal("CreateSession returned an empty ID")
	}
	if got := w.WorkingDir(); got == "" {
		t.Fatal("WorkingDir is empty")
	}

	texts := make(chan string, 16)
	var seen []string
	var seenMu sync.Mutex
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-w.events:
				switch ev := msg.(type) {
				case pubsub.Event[permission.PermissionRequest]:
					// Answer every prompt as the modal would.
					go w.PermissionGrant(ev.Payload)
				case pubsub.Event[message.Message]:
					if ev.Payload.Role != message.Assistant {
						continue
					}
					if text := ev.Payload.Content().Text; text != "" {
						seenMu.Lock()
						seen = append(seen, text)
						seenMu.Unlock()
						select {
						case texts <- text:
						default:
						}
					}
				}
			}
		}
	}()

	if err := w.AgentRun(ctx, sess.ID, "hello acp"); err != nil {
		t.Fatalf("AgentRun: %v", err)
	}

	deadline := time.After(90 * time.Second)
	for {
		select {
		case text := <-texts:
			if expect != "*" && !strings.Contains(text, expect) {
				continue
			}
			assertToolCalls(t, ctx, w, sess.ID)
			return
		case <-deadline:
			seenMu.Lock()
			defer seenMu.Unlock()
			t.Fatalf("timed out waiting for streamed assistant text; saw %q", seen)
		}
	}
}
