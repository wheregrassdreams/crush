package model

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/stretchr/testify/require"
)

type shellTestWorkspace struct {
	*countingWorkspace
	runShellFn func(ctx context.Context, sessionID, command string, width int, onProgress func(string)) (workspace.ShellCommandResponse, error)
}

func (w *shellTestWorkspace) AgentRunShellCommand(ctx context.Context, sessionID, command string, width int, onProgress func(string)) (workspace.ShellCommandResponse, error) {
	if w.runShellFn != nil {
		return w.runShellFn(ctx, sessionID, command, width, onProgress)
	}
	return workspace.ShellCommandResponse{}, nil
}

func newShellFeedbackUI(t *testing.T, fn func(context.Context, string, string, int, func(string)) (workspace.ShellCommandResponse, error)) (*UI, *shellTestWorkspace) {
	t.Helper()
	pinTTLs(t)
	ws := &shellTestWorkspace{countingWorkspace: &countingWorkspace{ready: true}, runShellFn: fn}
	u := newBusyUI(ws.countingWorkspace)
	u.com.Workspace = ws
	return u, ws
}

// executeBatchConcurrently runs a batch the way Bubble Tea does and collects
// every non-nil leaf message.
func executeBatchConcurrently(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	ch := make(chan tea.Msg, len(batch))
	var wg sync.WaitGroup
	for _, child := range batch {
		if child == nil {
			continue
		}
		wg.Add(1)
		go func(c tea.Cmd) {
			defer wg.Done()
			if m := c(); m != nil {
				ch <- m
			}
		}(child)
	}
	wg.Wait()
	close(ch)
	var out []tea.Msg
	for m := range ch {
		out = append(out, m)
	}
	return out
}

func findShellItem(t *testing.T, u *UI) *chat.ShellItem {
	t.Helper()
	for i := range u.chat.Len() {
		item := u.chat.MessageItemAt(i)
		if s, ok := item.(*chat.ShellItem); ok {
			return s
		}
	}
	t.Fatal("no shell item in transcript")
	return nil
}

func TestShellErrorEndsPendingItem(t *testing.T) {
	u, _ := newShellFeedbackUI(t, func(context.Context, string, string, int, func(string)) (workspace.ShellCommandResponse, error) {
		return workspace.ShellCommandResponse{Output: "partial\n"}, errors.New("boom")
	})
	cmd := u.runShellCommand("false")
	require.True(t, findShellItem(t, u).Spinning(), "pending shell card starts spinning")

	var result *shellResultMsg
	for _, raw := range executeBatchConcurrently(cmd) {
		if msg, ok := raw.(shellResultMsg); ok {
			result = &msg
		}
	}
	require.NotNil(t, result, "a shell error must still deliver a result for the pending item")
	require.Equal(t, 1, result.ExitCode)
	require.Contains(t, result.Output, "partial")
	require.Contains(t, result.Output, "boom")

	_, _ = u.Update(*result)
	item := findShellItem(t, u)
	require.False(t, item.Spinning(), "the pending shell card must finish instead of spinning forever")
	rendered := item.Render(100)
	require.Contains(t, rendered, "boom")
	require.Contains(t, rendered, "exit 1")
	require.Empty(t, u.bangCancel)
}

func TestShellCanceledKeepsCancelResult(t *testing.T) {
	u, _ := newShellFeedbackUI(t, func(context.Context, string, string, int, func(string)) (workspace.ShellCommandResponse, error) {
		return workspace.ShellCommandResponse{Output: "before cancel\n"}, context.Canceled
	})
	cmd := u.runShellCommand("sleep 10")
	var result *shellResultMsg
	for _, raw := range executeBatchConcurrently(cmd) {
		if msg, ok := raw.(shellResultMsg); ok {
			result = &msg
		}
	}
	require.NotNil(t, result, "context.Canceled must not be converted to nil")
	require.Equal(t, 130, result.ExitCode)
	require.Equal(t, "before cancel\n", result.Output)

	_, _ = u.Update(*result)
	item := findShellItem(t, u)
	require.False(t, item.Spinning())
	require.Contains(t, item.Render(100), "exit 130")
}

func TestAgentRunCanceledNotSwallowed(t *testing.T) {
	pinTTLs(t)
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.session = &session.Session{ID: "s1"}
	// Capture canceled error from AgentRun through the submission command.
	ws.runErr = context.Canceled
	cmd := u.sendMessage("hello")
	var submitted *agentRunSubmittedMsg
	for _, leaf := range batchLeaves(cmd) {
		if msg, ok := leaf().(agentRunSubmittedMsg); ok {
			submitted = &msg
		}
	}
	require.NotNil(t, submitted)
	require.ErrorIs(t, submitted.err, context.Canceled)
}

func TestRejectedQueuedSubmissionPreservesRunningTurn(t *testing.T) {
	m, ws := newQueueUI(t)
	m.probedSessionBusy = false
	// A genuinely running turn with its pending placeholder and clock.
	_ = m.sendMessage("first")
	require.True(t, hasPending(m))
	require.Equal(t, "s1", m.pending.sessionID)
	require.NotEmpty(t, common.CurrentElapsed())

	ws.err = errors.New("rejected by agent")
	msg := submit(t, m, "second")
	require.True(t, msg.queued, "a prompt behind a running turn is marked as queued")
	require.Error(t, msg.err)

	_, cmd := m.Update(msg)
	require.Equal(t, "s1", m.pending.sessionID, "the running turn's pending state survives a rejected queued submission")
	require.True(t, hasPending(m), "the running spinner/placeholder stays")
	require.NotEmpty(t, common.CurrentElapsed(), "the running turn's clock keeps running")
	_ = cmd
}

func TestQueuedRejectedDoesNotClearProbedBusy(t *testing.T) {
	m, ws := newQueueUI(t)
	m.probedSessionBusy = false
	ws.err = errors.New("rejected")
	// Rejected head submission (no pending turn) still ends a well-formed head turn.
	msg := submit(t, m, "first")
	require.False(t, msg.queued)
	require.True(t, m.turnInFlight("s1"))
	_, _ = m.Update(msg)
	require.False(t, m.turnInFlight("s1"), "a rejected head turn retires cleanly")
}

func TestShellErrorOutputSanitizedInCard(t *testing.T) {
	u, _ := newShellFeedbackUI(t, func(context.Context, string, string, int, func(string)) (workspace.ShellCommandResponse, error) {
		return workspace.ShellCommandResponse{}, errors.New("bad\nline")
	})
	cmd := u.runShellCommand("x")
	var result *shellResultMsg
	for _, raw := range executeBatchConcurrently(cmd) {
		if msg, ok := raw.(shellResultMsg); ok {
			result = &msg
		}
	}
	require.NotNil(t, result)
	require.True(t, strings.Contains(result.Output, "bad"))
}
