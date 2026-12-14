package model

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// insertAgentCommand puts an agent-advertised slash command in the composer,
// exactly like choosing it from the agent group in the palette. The agent
// owns execution.
func (m *UI) insertAgentCommand(text string) tea.Cmd {
	prevHeight := m.textarea.Height()
	m.textarea.SetValue(text)
	m.textarea.MoveToEnd()
	m.syncBangModeFromTextarea()
	m.focus = uiFocusEditor
	return tea.Batch(m.textarea.Focus(), m.handleTextareaHeightChange(prevHeight))
}

// compactConversation asks the connected agent to compact the current
// conversation. ACP has no client-requested compaction method, so the only
// honest path is a "compact" command the agent advertised. When there is
// none, this reports why nothing was sent; it never fabricates a "/compact"
// prompt for an agent that never opted into one.
func (m *UI) compactConversation() tea.Cmd {
	sessionID := m.currentSessionID()
	host, ok := m.com.Workspace.(workspace.CommandHost)
	if !ok || sessionID == "" {
		return util.ReportWarn("The connected agent does not expose a compaction command.")
	}
	for _, command := range host.Commands(sessionID) {
		if strings.EqualFold(strings.TrimSpace(command.Name), "compact") {
			return m.insertAgentCommand("/" + command.Name + " ")
		}
	}
	return util.ReportWarn("The connected agent does not expose a compaction command.")
}
