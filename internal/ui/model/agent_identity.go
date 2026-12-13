package model

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// agentIdentityUnknown stands in for a field the agent did not report. It is
// display copy only, never sent anywhere.
const agentIdentityUnknown = "unknown"

// formatAgentIdentity renders the /agent note. It names every field so a
// reader can tell an empty value ("unknown") from a negotiated one.
func formatAgentIdentity(name, title, version, profileID string, extensions []string, nativeQueue bool) string {
	ext := "none"
	if len(extensions) > 0 {
		ext = strings.Join(extensions, ", ")
	}
	queue := "off"
	if nativeQueue {
		queue = "on"
	}
	lines := []string{
		"Agent identity",
		"  Name:       " + valueOrUnknown(name),
		"  Title:      " + valueOrUnknown(title),
		"  Version:    " + valueOrUnknown(version),
		"  Profile:    " + valueOrUnknown(profileID),
		"  Extensions: " + ext,
		"  Native queue: " + queue,
	}
	return strings.Join(lines, "\n")
}

// valueOrUnknown substitutes the display placeholder for an empty value.
func valueOrUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return agentIdentityUnknown
	}
	return value
}

// showAgentIdentity appends the /agent report as a local note, or flashes a
// toast when there is no transcript to put it in. It never sends anything to
// the agent and never mutates the session store.
func (m *UI) showAgentIdentity() tea.Cmd {
	host, ok := m.com.Workspace.(workspace.AgentProfileHost)
	if !ok {
		return util.ReportWarn("The connected agent did not report an identity")
	}
	name, title, version, profileID, nativeQueue := host.AgentIdentity()
	text := formatAgentIdentity(name, title, version, profileID, host.AgentExtensions(), nativeQueue)

	// Without a session there is no transcript on screen; the status line
	// still carries the summary.
	if !m.hasSession() || m.chat == nil {
		return util.ReportInfo(strings.ReplaceAll(text, "\n", " · "))
	}
	m.chat.AppendMessages(chat.NewNoticeItem(m.com.Styles, text))
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
	return nil
}

// handleAgentCommand intercepts a typed /agent before it reaches the agent.
// It reports whether the value was handled, so any other slash command still
// follows the normal send path.
func (m *UI) handleAgentCommand(value string) (tea.Cmd, bool) {
	if !strings.EqualFold(strings.TrimSpace(value), "/agent") {
		return nil, false
	}
	if _, ok := m.com.Workspace.(workspace.AgentProfileHost); !ok {
		return nil, false
	}
	return m.showAgentIdentity(), true
}
