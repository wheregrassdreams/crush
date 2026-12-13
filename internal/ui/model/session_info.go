package model

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// infoDialogMsg asks the Update loop to open the read-only information dialog.
type infoDialogMsg struct {
	title string
	body  string
}

// sessionRenamedMsg reports a local title change after SaveSession.
type sessionRenamedMsg struct {
	session session.Session
}

// copyLastResponse copies the last assistant reply to the clipboard.
func (m *UI) copyLastResponse() tea.Cmd {
	msg := m.chat.LastAssistantMessage()
	if msg == nil {
		return util.ReportInfo("No assistant response to copy yet.")
	}
	return common.CopyToClipboard(msg.Content().Text, "Response copied to clipboard")
}

// openInfoDialog shows a read-only dialog, bringing an existing one forward.
func (m *UI) openInfoDialog(title, body string) {
	if m.dialog.ContainsDialog(dialog.InfoID) {
		m.dialog.BringToFront(dialog.InfoID)
		return
	}
	m.dialog.OpenDialog(dialog.NewInfo(m.com, title, body))
}

// sessionStatusInfo gathers the client-visible session facts off the update
// loop. ACP owns the conversation, so the message count comes from the
// workspace's transcript rather than a client-side counter.
func (m *UI) sessionStatusInfo() tea.Cmd {
	if !m.hasSession() {
		return util.CmdHandler(infoDialogMsg{
			title: "Session Status",
			body:  "No active session.",
		})
	}
	sess := *m.session
	model := m.com.Workspace.AgentModel()
	cwd := m.com.Workspace.WorkingDir()
	mode := "code"
	if m.mode == uiInputModePlan {
		mode = "plan"
	}
	permissionMode := permissionModeName(m.permModeCached())

	return func() tea.Msg {
		count := int64(-1)
		msgs, err := m.com.Workspace.ListMessages(context.Background(), sess.ID)
		if err == nil {
			count = int64(len(msgs))
		}

		modelLabel := model.Name
		if modelLabel == "" {
			modelLabel = model.ModelCfg.Model
		}
		if modelLabel == "" {
			modelLabel = "unknown"
		} else if model.ModelCfg.Model != "" && model.ModelCfg.Model != modelLabel {
			modelLabel += " (" + model.ModelCfg.Model + ")"
		}

		lines := []string{
			"Session:   " + sess.ID,
			"Title:     " + session.DisplayTitle(sess),
			"Agent:     " + cmpOr(model.Agent, "unknown"),
			"Model:     " + modelLabel,
			"Mode:      " + mode + " (" + permissionMode + ")",
			"Directory: " + cwd,
			"Messages:  " + formatCount(count),
		}
		if count < 0 {
			lines[len(lines)-1] = "Messages:  unavailable"
		}
		return infoDialogMsg{title: "Session Status", body: strings.Join(lines, "\n")}
	}
}

// usageInfo reports the token and cost snapshot the agent sent through
// usage_update, or says plainly that the agent sends none.
func (m *UI) usageInfo() tea.Cmd {
	sessionID := m.currentSessionID()
	var sess session.Session
	if m.session != nil {
		sess = *m.session
	}
	return func() tea.Msg {
		if host, ok := m.com.Workspace.(workspace.UsageHost); ok {
			if usage, reported := host.Usage(sessionID); reported {
				return infoDialogMsg{title: "Token Usage", body: formatUsage(usage)}
			}
		}

		// A workspace that keeps its own counters (the in-process Crush
		// workspace) has no UsageHost but still fills the session fields.
		tokens := sess.PromptTokens + sess.CompletionTokens
		if tokens > 0 || sess.Cost > 0 {
			lines := []string{"Context: " + formatTokens(tokens) + " tokens"}
			if sess.Cost > 0 {
				lines = append(lines, "Cost: "+formatCost(sess.Cost, ""))
			}
			return infoDialogMsg{title: "Token Usage", body: strings.Join(lines, "\n")}
		}

		return infoDialogMsg{
			title: "Token Usage",
			body:  "The agent does not report usage.",
		}
	}
}

// openRenameSessionDialog opens the title prompt for the current session.
func (m *UI) openRenameSessionDialog() tea.Cmd {
	if !m.hasSession() {
		return util.ReportInfo("Start a conversation to name the session.")
	}
	if m.dialog.ContainsDialog(dialog.RenameSessionID) {
		m.dialog.BringToFront(dialog.RenameSessionID)
		return nil
	}
	m.dialog.OpenDialog(dialog.NewRenameSession(m.com, m.session.Title))
	return nil
}

// renameSession saves the new title through the workspace, which keeps it as
// a local override that wins over the title the agent reports later.
func (m *UI) renameSession(title string) tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("No active session to rename.")
	}
	sess := *m.session
	sess.Title = title
	return func() tea.Msg {
		saved, err := m.com.Workspace.SaveSession(context.Background(), sess)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("rename session: %w", err))
		}
		return sessionRenamedMsg{session: saved}
	}
}

// cmpOr returns value when it is non-empty, otherwise fallback.
func cmpOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// formatCount renders a message count, or "unavailable".
func formatCount(count int64) string {
	if count < 0 {
		return "unavailable"
	}
	return fmt.Sprintf("%d", count)
}

// formatUsage renders one ACP usage snapshot.
func formatUsage(usage workspace.SessionUsage) string {
	context := "Context: " + formatTokens(usage.Used)
	if usage.Size > 0 {
		context += " / " + formatTokens(usage.Size)
	}
	context += " tokens"
	if usage.Size > 0 {
		context += fmt.Sprintf(" (%.1f%%)", float64(usage.Used)/float64(usage.Size)*100)
	}
	lines := []string{context}
	if usage.Cost > 0 || usage.Currency != "" {
		lines = append(lines, "Cost: "+formatCost(usage.Cost, usage.Currency))
	}
	return strings.Join(lines, "\n")
}

// formatTokens shortens a token count the way the sidebar does.
func formatTokens(tokens int64) string {
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(tokens)/1_000_000)
	case tokens >= 1_000:
		return fmt.Sprintf("%.1fK", float64(tokens)/1_000)
	default:
		return fmt.Sprintf("%d", tokens)
	}
}

// formatCost renders a cost with its currency, if the agent supplied one.
func formatCost(cost float64, currency string) string {
	text := fmt.Sprintf("%.4f", cost)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if currency != "" {
		text += " " + currency
	}
	return text
}
