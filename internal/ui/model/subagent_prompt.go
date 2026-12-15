package model

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// subagentPromptTimeout bounds one subagents.prompt request. The dialog stays
// open while it runs so a failure can be reported inline without losing the
// typed follow-up.
const subagentPromptTimeout = 10 * time.Second

// subagentPromptResultMsg carries the outcome of one subagents.prompt call.
type subagentPromptResultMsg struct {
	childSessionID string
	childLabel     string
	delivery       string
	messageID      string
	err            error
}

// openSubagentPrompt opens the follow-up prompt dialog on top of the child
// transcript, or brings an existing one to the front instead of stacking
// duplicates.
func (m *UI) openSubagentPrompt(parentSessionID string, subagent workspace.Subagent) {
	if m.dialog.ContainsDialog(dialog.SubagentPromptID) {
		m.dialog.BringToFront(dialog.SubagentPromptID)
		return
	}
	m.dialog.OpenDialog(dialog.NewSubagentPrompt(m.com, parentSessionID, subagent))
}

// submitSubagentPrompt sends one follow-up to a child through the workspace's
// optional SubagentControlHost. The prompt dialog remains open until the
// result arrives.
func (m *UI) submitSubagentPrompt(action dialog.ActionSubagentPrompt) tea.Cmd {
	ws := m.com.Workspace
	return func() tea.Msg {
		result := subagentPromptResultMsg{
			childSessionID: action.ChildSessionID,
			childLabel:     action.ChildLabel,
			delivery:       action.Delivery,
		}
		if ws == nil {
			result.err = errors.New("no workspace is connected")
			return result
		}
		host, ok := ws.(workspace.SubagentControlHost)
		if !ok {
			result.err = errors.New("subagent prompts are not available")
			return result
		}
		ctx, cancel := context.WithTimeout(context.Background(), subagentPromptTimeout)
		defer cancel()
		messageID, err := host.PromptSubagent(ctx, action.ChildSessionID, action.Text, action.Delivery)
		result.messageID = messageID
		result.err = err
		return result
	}
}

// handleSubagentPromptResult closes the prompt dialog on success and
// refreshes the transcript behind it. On failure it keeps the dialog and the typed text
// while showing the sanitized error inline and in the status bar.
func (m *UI) handleSubagentPromptResult(msg subagentPromptResultMsg) tea.Cmd {
	prompt, _ := m.dialog.Dialog(dialog.SubagentPromptID).(*dialog.SubagentPrompt)
	if msg.err != nil {
		errText := "Could not send follow-up: " + util.FormatError(msg.err)
		if prompt != nil {
			prompt.SetSubmitting(false)
			prompt.SetError(errText)
		}
		return util.ReportWarn(errText)
	}
	if prompt != nil {
		m.dialog.CloseDialog(dialog.SubagentPromptID)
	}
	label := strings.TrimSpace(msg.childLabel)
	if label == "" {
		label = "subagent"
	}
	verb := "queued for "
	if msg.delivery == dialog.SubagentPromptDeliverySteer {
		verb = "steered to "
	}
	cmds := []tea.Cmd{util.ReportInfo("Follow-up " + verb + label + ".")}
	if transcript, ok := m.dialog.Dialog(dialog.SubagentTranscriptID).(*dialog.SubagentTranscript); ok {
		cmds = append(cmds, transcript.Load())
	}
	return tea.Batch(cmds...)
}
