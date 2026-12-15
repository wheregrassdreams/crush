package model

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// sidebandCommandTimeout bounds one commands.execute round trip. Agent slash
// commands may legitimately run long (for example /compact awaits the full
// compaction summary before replying), so the bound is generous while still
// surfacing a clear timeout error instead of waiting forever.
const sidebandCommandTimeout = 10 * time.Minute

// sidebandCommandResultMsg carries the outcome of a sideband commands.execute
// call back into the UI event loop. The transcript renders a local notice and
// the status bar flashes the same result; no assistant turn is created.
type sidebandCommandResultMsg struct {
	sessionID string
	line      string
	result    workspace.CommandResult
	err       error
}

// sidebandCommandName extracts the command name from a slash line.
func sidebandCommandName(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "/") {
		return ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	return strings.TrimPrefix(fields[0], "/")
}

func matchesSidebandCommand(cmds []workspace.AgentCommand, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, cmd := range cmds {
		if strings.EqualFold(strings.TrimSpace(cmd.Name), name) {
			return true
		}
	}
	return false
}

// handleSidebandCommand intercepts a submitted slash line that matches a
// sideband-advertised command and executes it through commands.execute.
// Unknown slash text is not intercepted and keeps normal prompt semantics.
func (m *UI) handleSidebandCommand(line string) (tea.Cmd, bool) {
	sessionID := m.currentSessionID()
	if sessionID == "" || m.com == nil || m.com.Workspace == nil {
		return nil, false
	}
	host, ok := m.com.Workspace.(workspace.SidebandCommandHost)
	if !ok {
		return nil, false
	}
	name := sidebandCommandName(line)
	if name == "" || !matchesSidebandCommand(host.SidebandCommands(sessionID), name) {
		return nil, false
	}
	return m.executeSidebandCommand(host, sessionID, line), true
}

func (m *UI) executeSidebandCommand(host workspace.SidebandCommandHost, sessionID, line string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), sidebandCommandTimeout)
		defer cancel()
		result, err := host.ExecuteCommand(ctx, sessionID, line)
		return sidebandCommandResultMsg{
			sessionID: sessionID,
			line:      line,
			result:    result,
			err:       err,
		}
	}
}

// handleSidebandCommandResult renders a command result as a local transcript
// notice plus a status message. Errors are shown distinctly and never become
// an assistant message or an ACP prompt.
func (m *UI) handleSidebandCommandResult(msg sidebandCommandResultMsg) []tea.Cmd {
	command := "/" + sidebandCommandName(msg.line)
	if command == "/" {
		command = msg.line
	}
	switch {
	case msg.err != nil:
		text := command + " failed: " + util.FormatError(msg.err)
		m.queueOrAppendNotice(msg.sessionID, text)
		return []tea.Cmd{util.ReportError(errors.New(text))}
	case !msg.result.Matched:
		// The cached advertisement was stale; fall back to ordinary prompt
		// semantics rather than swallowing the user's slash text.
		if msg.sessionID != m.currentSessionID() {
			return nil
		}
		return []tea.Cmd{m.sendMessageInternal(msg.line, false)}
	case msg.result.Kind != "success":
		detail := util.SanitizeText(strings.TrimSpace(msg.result.Text))
		if detail == "" {
			detail = "command failed"
		}
		text := command + " failed: " + detail
		m.queueOrAppendNotice(msg.sessionID, text)
		return []tea.Cmd{util.ReportError(errors.New(text))}
	default:
		detail := util.SanitizeText(strings.TrimSpace(msg.result.Text))
		text := command + " completed."
		if detail != "" {
			text = command + ": " + detail
		}
		m.queueOrAppendNotice(msg.sessionID, text)
		return []tea.Cmd{util.ReportInfo(text)}
	}
}
