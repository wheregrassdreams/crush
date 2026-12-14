package dialog

import (
	"strings"

	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	"github.com/charmbracelet/x/ansi"
)

// sessionResumeState is what the sessions dialog knows about reopening the
// listed sessions with the connected agent. known is false when the
// workspace does not report resume capabilities, in which case the dialog
// keeps every row actionable instead of guessing.
type sessionResumeState struct {
	known  bool
	load   bool
	resume bool
	agent  string
}

// sessionResumeFromWorkspace reads the optional capabilities used to
// preflight a resume. Agent identity and resume support live on separate
// optional interfaces, so a workspace may report one without the other.
func sessionResumeFromWorkspace(ws workspace.Workspace) sessionResumeState {
	var state sessionResumeState
	if ws == nil {
		return state
	}
	if host, ok := ws.(workspace.AgentProfileHost); ok {
		name, title, _, _, _ := host.AgentIdentity()
		state.agent = strings.TrimSpace(title)
		if state.agent == "" {
			state.agent = strings.TrimSpace(name)
		}
	}
	if host, ok := ws.(workspace.SessionResumeHost); ok {
		state.load, state.resume = host.SessionResumeCapabilities()
		state.known = true
	}
	return state
}

// supported reports whether the connected agent can reopen a listed
// session. Unknown capabilities count as supported so the picker never
// blocks a choice it cannot reason about.
func (s sessionResumeState) supported() bool {
	return !s.known || s.load || s.resume
}

// agentLabel names the connected agent in the banner and in the reason on a
// blocked row.
func (s sessionResumeState) agentLabel() string {
	if s.agent != "" {
		return s.agent
	}
	return "the connected agent"
}

// blockReason explains why no listed session can be reopened.
func (s sessionResumeState) blockReason() string {
	return "Sessions cannot be resumed by " + s.agentLabel()
}

// banner renders the one-line status above the list. It names the agent and
// says whether resume works, or why every row is read-only. It returns an
// empty string when the workspace reports no capabilities.
func (s sessionResumeState) banner(t *styles.Styles, width int) string {
	if !s.known || width <= 0 {
		return ""
	}
	text := "Resume sessions with " + s.agentLabel()
	if !s.supported() {
		text = s.blockReason() + "; these rows cannot be reopened"
	}
	return t.Dialog.SecondaryText.Render(ansi.Truncate(text, width, "…"))
}
