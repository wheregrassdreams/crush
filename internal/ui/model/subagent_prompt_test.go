package model

import (
	"context"
	"errors"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/stretchr/testify/require"
)

type promptCall struct {
	childID  string
	text     string
	delivery string
}

type promptTestWorkspace struct {
	*transcriptSidebarWorkspace

	mu          sync.Mutex
	promptCalls []promptCall
	promptErr   error
	messageID   string
}

func (w *promptTestWorkspace) PromptSubagent(_ context.Context, childSessionID, text, delivery string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.promptCalls = append(w.promptCalls, promptCall{childID: childSessionID, text: text, delivery: delivery})
	if w.promptErr != nil {
		return "", w.promptErr
	}
	if w.messageID == "" {
		return "msg-1", nil
	}
	return w.messageID, nil
}

var _ workspace.SubagentControlHost = (*promptTestWorkspace)(nil)

func newPromptTestUI(t *testing.T) (*UI, *promptTestWorkspace) {
	t.Helper()
	u, base := newTranscriptSidebarUI(t, workspace.Subagent{
		SessionID:         "child-1",
		Title:             "Explore parser",
		State:             workspace.SubagentWorking,
		CanReadTranscript: true,
		CanPrompt:         true,
		CanInterrupt:      true,
	})
	ws := &promptTestWorkspace{transcriptSidebarWorkspace: base}
	u.com.Workspace = ws
	u.dialog.OpenDialog(dialog.NewSubagentTranscript(u.com, "parent", u.sessionSubagents[0]))
	return u, ws
}

func TestSubagentTranscriptPromptQueuesAndSteersWithSuccessFeedback(t *testing.T) {
	t.Parallel()

	u, ws := newPromptTestUI(t)
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID))

	// Pressing p on the transcript opens the follow-up dialog on top of it.
	u.handleDialogMsg(tea.KeyPressMsg{Code: 'p', Text: "p"})
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentPromptID))
	open, ok := u.dialog.Dialog(dialog.SubagentPromptID).(*dialog.SubagentPrompt)
	require.True(t, ok)
	require.Equal(t, "child-1", open.Subagent().SessionID)

	// Paste a follow-up, switch delivery to steer, and submit.
	u.handleDialogMsg(tea.PasteMsg{Content: "Please check edge cases"})
	u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyTab})
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	require.True(t, open.Submitting())
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentPromptID), "dialog stays open until the request succeeds")

	msgs := collectLeafMsgs(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(subagentPromptResultMsg)
	require.True(t, ok)
	ws.mu.Lock()
	require.Equal(t, []promptCall{{childID: "child-1", text: "Please check edge cases", delivery: "steer"}}, ws.promptCalls)
	ws.mu.Unlock()

	_, follow := u.Update(result)
	require.False(t, u.dialog.ContainsDialog(dialog.SubagentPromptID), "success closes the prompt dialog")
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentTranscriptID), "the transcript stays open underneath")
	info, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, info.Type)
	require.Contains(t, info.Msg, "Follow-up steered to Explore parser")
}

func TestSubagentTranscriptPromptKeepsDraftAndShowsBackendError(t *testing.T) {
	t.Parallel()

	u, ws := newPromptTestUI(t)
	ws.mu.Lock()
	ws.promptErr = errors.New("rpc failed: context deadline exceeded")
	ws.mu.Unlock()

	u.handleDialogMsg(tea.KeyPressMsg{Code: 'p', Text: "p"})
	u.handleDialogMsg(tea.PasteMsg{Content: "Retry the failing test"})
	cmd := u.handleDialogMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, cmd)
	msgs := collectLeafMsgs(cmd)
	require.Len(t, msgs, 1)
	result, ok := msgs[0].(subagentPromptResultMsg)
	require.True(t, ok)
	require.Error(t, result.err)

	_, follow := u.Update(result)
	require.True(t, u.dialog.ContainsDialog(dialog.SubagentPromptID), "failure keeps the dialog open")
	open, ok := u.dialog.Dialog(dialog.SubagentPromptID).(*dialog.SubagentPrompt)
	require.True(t, ok)
	require.False(t, open.Submitting(), "a failed request becomes editable again")
	require.Equal(t, "Retry the failing test", open.Text(), "the draft is preserved")
	require.Contains(t, open.ErrText(), "Could not send follow-up")
	require.Contains(t, open.ErrText(), "rpc failed")
	info, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not send follow-up")
}

func TestSubagentPromptActionWarnsWhenCapabilityUnavailable(t *testing.T) {
	t.Parallel()

	// A workspace without SubagentControlHost cannot receive prompts.
	u := newFrameTestUI(t)
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = nil
	cmd := u.submitSubagentPrompt(dialog.ActionSubagentPrompt{
		ParentSessionID: "parent",
		ChildSessionID:  "child-1",
		ChildLabel:      "Explore parser",
		Text:            "hello",
		Delivery:        dialog.SubagentPromptDeliveryQueue,
	})
	require.NotNil(t, cmd)
	result, ok := cmd().(subagentPromptResultMsg)
	require.True(t, ok)
	require.ErrorContains(t, result.err, "subagent prompts are not available")
	_, follow := u.Update(result)
	info, ok := firstInfoMsg(collectLeafMsgs(follow))
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, info.Type)
	require.Contains(t, info.Msg, "Could not send follow-up")
}
