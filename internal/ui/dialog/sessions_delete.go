package dialog

import "github.com/charmbracelet/crush/internal/workspace"

// sessionDeleteState is what the sessions dialog knows about removing a
// session. hideOnly is true only when the workspace explicitly reports a
// close-only agent; workspaces that report no capability keep the plain
// delete wording so local workspaces are unchanged.
type sessionDeleteState struct {
	known     bool
	supported bool
}

// sessionDeleteFromWorkspace reads the optional delete capability.
func sessionDeleteFromWorkspace(ws workspace.Workspace) sessionDeleteState {
	var state sessionDeleteState
	if ws == nil {
		return state
	}
	if host, ok := ws.(workspace.SessionDeleteHost); ok {
		state.supported = host.SessionDeleteCapabilities()
		state.known = true
	}
	return state
}

// hideOnly reports whether deleting only hides the row locally and leaves the
// session on the agent.
func (s sessionDeleteState) hideOnly() bool {
	return s.known && !s.supported
}

// actionLabel is the short name used in the key help for removing a session.
func (s sessionDeleteState) actionLabel() string {
	if s.hideOnly() {
		return "hide"
	}
	return "delete"
}

// confirmation is the text shown before the user confirms removal.
func (s sessionDeleteState) confirmation() string {
	if s.hideOnly() {
		return "Hide this session from the list? It still exists on the agent."
	}
	return "Delete this session?"
}
