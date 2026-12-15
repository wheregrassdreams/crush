package model

import (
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
	host, ok := m.com.Workspace.(workspace.StrategyHost)
	if !ok || sessionID == "" {
		return util.ReportWarn("The connected agent does not expose a compaction command.")
	}
	strategy, err := host.ResolveForSession(workspace.ActionCompact, sessionID)
	if err != nil {
		return util.ReportWarn("The connected agent does not expose a compaction command: " + err.Error())
	}
	if strategy.Kind != workspace.StrategyCompactCommand || strategy.Command == "" {
		return util.ReportWarn("The connected agent does not expose a compaction command.")
	}
	line := "/" + strategy.Command
	// A sideband-advertised compact command is executable immediately through
	// commands.execute. ACP-advertised commands stay inserted into the
	// composer because the agent owns their execution.
	if host, ok := m.com.Workspace.(workspace.SidebandCommandHost); ok &&
		matchesSidebandCommand(host.SidebandCommands(sessionID), strategy.Command) {
		return m.executeSidebandCommand(host, sessionID, line)
	}
	return m.insertAgentCommand(line + " ")
}
