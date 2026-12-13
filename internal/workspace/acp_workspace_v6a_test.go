package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/bang"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
)

// resolveDir returns the physical path of dir, so comparing a shell's pwd
// with the Go working directory does not fail on symlinked temp roots.
func resolveDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	return resolved
}

// shellCommandParts collects every message.ShellCommand part in msgs.
func shellCommandParts(msgs []message.Message) []message.ShellCommand {
	var out []message.ShellCommand
	for _, msg := range msgs {
		for _, part := range msg.Parts {
			if shell, ok := part.(message.ShellCommand); ok {
				out = append(out, shell)
			}
		}
	}
	return out
}

// TestACPWorkspaceBangRunsAndPersists runs `!` commands through the
// workspace: the working directory persists between them, the output is kept
// in the local transcript, and nothing is sent to the agent.
func TestACPWorkspaceBangRunsAndPersists(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the bang runner uses bash semantics")
	}
	w, ctx := startACPWorkspace(t)
	// Keep the runner's cwd/env state out of the user's cache directory.
	w.bang = bang.New(t.TempDir())

	sess, err := w.CreateSession(ctx, "bang")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	start, err := w.AgentRunShellCommand(ctx, sess.ID, "pwd", 80, nil)
	require.NoError(t, err)
	require.Equal(t, resolveDir(t, w.WorkingDir()), resolveDir(t, strings.TrimSpace(start.Output)))

	_, err = w.AgentRunShellCommand(ctx, sess.ID, "cd /tmp", 80, nil)
	require.NoError(t, err)

	after, err := w.AgentRunShellCommand(ctx, sess.ID, "pwd", 80, nil)
	require.NoError(t, err)
	require.Equal(t, "/tmp", strings.TrimSpace(after.Output),
		"the working directory must persist across ! commands")

	// The command is a local message.ShellCommand part, and the stored copy
	// is the one the TUI dedupes against the live item.
	msgs, err := w.ListMessages(ctx, sess.ID)
	require.NoError(t, err)
	commands := shellCommandParts(msgs)
	require.Len(t, commands, 3)
	require.Equal(t, "pwd", commands[0].Command)
	require.Equal(t, "cd /tmp", commands[1].Command)
	require.Equal(t, "pwd", commands[2].Command)
	require.Equal(t, "/tmp\n", commands[2].Output)
	require.Zero(t, commands[2].ExitCode)

	// ...and no prompt reached the agent: a `!` command is not a user turn.
	for _, msg := range msgs {
		if msg.Role != message.User {
			continue
		}
		for _, part := range msg.Parts {
			_, isText := part.(message.TextContent)
			require.False(t, isText, "a bang command must not become a prompt")
		}
	}

	// Each command was announced with a CreatedEvent carrying the shell
	// part, which is how the TUI learns about output it did not run live.
	shellEvents := 0
	for draining := true; draining; {
		select {
		case raw := <-w.events:
			ev, ok := raw.(pubsub.Event[message.Message])
			if !ok || ev.Type != pubsub.CreatedEvent {
				continue
			}
			if len(shellCommandParts([]message.Message{ev.Payload})) == 1 {
				shellEvents++
			}
		default:
			draining = false
		}
	}
	require.Equal(t, 3, shellEvents)
}

// TestACPWorkspaceSystemPromptSent checks that context files in the working
// directory arrive as the append-only system prompt of session/new.
func TestACPWorkspaceSystemPromptSent(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"),
		[]byte("Project rule: always answer in lowercase.\n"), 0o644))
	t.Chdir(dir)

	w, ctx := startACPWorkspace(t)
	require.True(t, w.Capabilities().SystemPrompt, "the mock agent advertises systemPrompt")

	sess, err := w.CreateSession(ctx, "sysprompt")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	log := collectTexts(ctx, w)
	require.NoError(t, w.AgentRun(ctx, sess.ID, "hello"))
	log.waitFor(t, "[sysprompt=# Project-Specific", 90*time.Second)
	require.NotContains(t, log.latest(), "[sysprompt=none]")
}

// TestACPWorkspaceSystemPromptGated checks that an agent which does not
// advertise systemPrompt support receives no system prompt at all, even when
// context files exist.
func TestACPWorkspaceSystemPromptGated(t *testing.T) {
	t.Setenv("ACP_MOCK_NO_SYSTEM_PROMPT", "1")

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"),
		[]byte("Project rule: always answer in lowercase.\n"), 0o644))
	t.Chdir(dir)

	w, ctx := startACPWorkspace(t)
	require.False(t, w.Capabilities().SystemPrompt,
		"the agent is told not to advertise systemPrompt")

	sess, err := w.CreateSession(ctx, "sysprompt gated")
	require.NoError(t, err)
	require.NoError(t, w.SetCurrentSession(ctx, sess.ID))

	log := collectTexts(ctx, w)
	require.NoError(t, w.AgentRun(ctx, sess.ID, "hello"))
	log.waitFor(t, "[sysprompt=none]", 90*time.Second)
	require.NotContains(t, log.latest(), "Project-Specific")
}
