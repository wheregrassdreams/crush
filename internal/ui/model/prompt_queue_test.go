package model

import (
	"context"
	"errors"
	"slices"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/stretchr/testify/require"
)

func TestPromptQueue_DuplicateTextMatchesOneToOne(t *testing.T) {
	t.Parallel()

	var queue promptQueue
	queue.SetFetched([]string{"continue"})
	queue.Add("continue")
	require.Equal(t, []string{"continue", "continue"}, queue.Items())

	// The fetch still reporting only the first one claims the pending
	// copy: the known, brief under-count.
	queue.SetFetched([]string{"continue"})
	require.Equal(t, 1, queue.Shown())

	queue.SetFetched([]string{"continue", "continue"})
	require.Equal(t, 2, queue.Shown())
}

func TestPromptQueue_SettledPrunedOnNextFetch(t *testing.T) {
	t.Parallel()

	var queue promptQueue
	id := queue.Add("next")
	queue.Settle(id)
	require.Equal(t, []string{"next"}, queue.Items(), "settled prompts show until the next fetch")
	queue.ClearServer()
	require.Zero(t, queue.Shown())
}

// queueWorkspace is a countingWorkspace whose AgentRun enqueues the prompt
// behind the busy turn, or fails with err.
type queueWorkspace struct {
	*countingWorkspace
	err error
}

func (w *queueWorkspace) AgentRun(_ context.Context, _ string, prompt string, _ ...message.Attachment) error {
	if w.err != nil {
		return w.err
	}
	w.queued = append(w.queued, prompt)
	return nil
}

// newQueueUI returns a UI whose session s1 has a turn in flight.
func newQueueUI(t *testing.T) (*UI, *queueWorkspace) {
	t.Helper()
	pinTTLs(t)
	ws := &queueWorkspace{countingWorkspace: &countingWorkspace{ready: true, agentBusy: true}}
	m := newBusyUI(ws.countingWorkspace)
	m.com.Workspace = ws
	warmCaches(m, true)
	m.probedSession, m.probedSessionBusy = "s1", true
	return m, ws
}

// submit sends prompt and runs the submission, returning the
// agentRunSubmittedMsg without applying it.
func submit(t *testing.T, m *UI, prompt string) agentRunSubmittedMsg {
	t.Helper()
	var submitted *agentRunSubmittedMsg
	for _, cmd := range batchCommands(m.sendMessage(prompt)) {
		if cmd == nil {
			continue
		}
		if msg, ok := cmd().(agentRunSubmittedMsg); ok {
			submitted = &msg
		}
	}
	require.NotNil(t, submitted)
	return *submitted
}

// batchCommands runs cmd and normalizes its result into the individual
// commands a Bubble Tea batch would have carried. The submission path may
// return a single command directly when no other work is queued.
func batchCommands(cmd tea.Cmd) []tea.Cmd {
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		return batch
	}
	return []tea.Cmd{func() tea.Msg { return msg }}
}

// fetch applies a queue fetch of the workspace's current queue.
func fetch(m *UI, ws *queueWorkspace) {
	m.applyPromptQueue(promptQueueMsg{forSession: "s1", gen: m.promptQueueGen, prompts: ws.queued})
}

func TestQueuedPrompt_ShowsOnSubmit(t *testing.T) {
	m, ws := newQueueUI(t)

	batch := m.sendMessage("next")
	require.Equal(t, []string{"next"}, m.promptQueue.Items(), "the pill shows before the agent enqueues")

	// The agent enqueues it; the confirming fetch shows it once.
	for _, cmd := range batchCommands(batch) {
		if cmd == nil {
			continue
		}
		if msg, ok := cmd().(agentRunSubmittedMsg); ok {
			_, next := m.Update(msg)
			runCmds(m, next)
		}
	}
	require.Equal(t, []string{"next"}, ws.queued)
	require.Equal(t, []string{"next"}, m.promptQueue.Items())
}

func TestQueuedPrompt_RejectedSubmitLeavesPill(t *testing.T) {
	m, ws := newQueueUI(t)
	ws.err = errors.New("no")

	msg := submit(t, m, "next")
	require.Equal(t, 1, m.promptQueue.Shown())

	_, next := m.Update(msg)
	runCmds(m, next)
	require.Zero(t, m.promptQueue.Shown(), "a rejected prompt leaves the pill once its fetch lands")
}

// TestQueuedPrompt_DequeuedBeforeSubmitSettles covers a fetch that sees the
// prompt, then the turn consuming it, all before AgentRun returns: the
// consumed prompt must not come back.
func TestQueuedPrompt_DequeuedBeforeSubmitSettles(t *testing.T) {
	m, ws := newQueueUI(t)

	msg := submit(t, m, "next")
	fetch(m, ws)
	require.Equal(t, []string{"next"}, m.promptQueue.Items())

	ws.queued = nil
	fetch(m, ws)
	require.Zero(t, m.promptQueue.Shown(), "a consumed prompt must not reappear")

	_, next := m.Update(msg)
	runCmds(m, next)
	require.Zero(t, m.promptQueue.Shown())
}

func TestQueuedPrompt_SessionSwitchDropsPending(t *testing.T) {
	m, ws := newQueueUI(t)

	submit(t, m, "next")
	ws.queued = nil
	_, cmd := m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Zero(t, m.promptQueue.Shown())
	runCmds(m, cmd)
	require.Zero(t, m.promptQueue.Shown())
}

// Optimistic pending prompts count as queued for esc: clearing empties both
// the pending pill and the server queue and reports what happened.
func TestQueuedPrompt_EscClearsPendingAndToasts(t *testing.T) {
	m, ws := newQueueUI(t)

	submit(t, m, "next")
	ws.queued = nil
	require.Equal(t, 1, m.promptQueue.Shown())

	cmd := m.cancelAgent()
	require.NotNil(t, cmd)
	info, ok := cmd().(util.InfoMsg)
	require.True(t, ok, "clearing the queue shows a toast")
	require.Contains(t, info.Msg, "Cleared 1 queued prompt")
	require.False(t, m.isCanceling, "clearing the queue does not arm cancel")
	require.Equal(t, 1, ws.clearQueueCalls)
	require.Zero(t, ws.cancelCalls)
	require.Zero(t, m.promptQueue.Shown(), "optimistic pending prompts clear too")
}

// The esc hint must match what esc does: pending prompts are clearable too.
func TestQueuedPrompt_EscHelpMatchesQueue(t *testing.T) {
	m, ws := newQueueUI(t)
	m.state = uiChat
	escHelp := func(binds []key.Binding) string {
		for _, b := range binds {
			if b.Help().Key == "esc" {
				return b.Help().Desc
			}
		}
		return ""
	}
	escHelps := func() []string {
		return []string{escHelp(m.ShortHelp()), escHelp(slices.Concat(m.FullHelp()...))}
	}

	submit(t, m, "next")
	ws.queued = nil
	require.Equal(t, []string{"clear queue", "clear queue"}, escHelps())

	ws.queued = []string{"next"}
	fetch(m, ws)
	require.Equal(t, []string{"clear queue", "clear queue"}, escHelps())
}

func TestQueuedPrompt_HiddenNeverShows(t *testing.T) {
	m, _ := newQueueUI(t)

	_ = m.sendMessageInternal("continue the plan", true)
	require.Zero(t, m.promptQueue.Shown(), "a hidden prompt stays out of the pill")
}
