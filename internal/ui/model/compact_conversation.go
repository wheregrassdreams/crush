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
	if sessionID == "" || m.com == nil || m.com.Workspace == nil {
		return util.ReportWarn("The connected agent does not expose a compaction command.")
	}
	var resolveErr error
	if host, ok := m.com.Workspace.(workspace.StrategyHost); ok {
		strategy, err := host.ResolveForSession(workspace.ActionCompact, sessionID)
		if err == nil && strategy.Kind == workspace.StrategyCompactCommand && strategy.Command != "" {
			return m.runCompactCommand(sessionID, strategy.Command)
		}
		resolveErr = err
	}
	// A sideband-advertised compact command is executable even when the
	// strategy table has no entry (for example a workspace that only exposes
	// the sideband command host in tests or partial setups).
	if host, ok := m.com.Workspace.(workspace.SidebandCommandHost); ok {
		for _, cmd := range host.SidebandCommands(sessionID) {
			if commandIsCompact(cmd) {
				return m.runCompactCommand(sessionID, cmd.Name)
			}
		}
	}
	if host, ok := m.com.Workspace.(workspace.CommandHost); ok {
		for _, cmd := range host.Commands(sessionID) {
			if commandIsCompact(cmd) {
				return m.runCompactCommand(sessionID, cmd.Name)
			}
		}
	}
	if resolveErr != nil {
		return util.ReportWarn("The connected agent does not expose a compaction command: " + resolveErr.Error())
	}
	return util.ReportWarn("The connected agent does not expose a compaction command.")
}

func commandIsCompact(cmd workspace.AgentCommand) bool {
	name := strings.TrimSpace(cmd.Name)
	if strings.EqualFold(name, "compact") {
		return true
	}
	for _, identity := range []string{cmd.DefinitionID, cmd.Source} {
		if strings.EqualFold(strings.TrimSpace(identity), "@deepseek-ai/dsh-command-compact") {
			return true
		}
	}
	return false
}

// runCompactCommand executes a sideband-advertised compact command directly,
// or inserts an ACP-advertised one into the composer for the agent to run.
func (m *UI) runCompactCommand(sessionID, command string) tea.Cmd {
	command = strings.TrimSpace(command)
	if command == "" {
		return util.ReportWarn("The connected agent does not expose a compaction command.")
	}
	line := "/" + command
	if host, ok := m.com.Workspace.(workspace.SidebandCommandHost); ok &&
		matchesSidebandCommand(host.SidebandCommands(sessionID), command) {
		return m.executeSidebandCommand(host, sessionID, line)
	}
	return m.insertAgentCommand(line + " ")
}
