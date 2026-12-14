package workspace

// SessionDeleteHost is the optional capability for workspaces whose agent
// can remove a session on its side. A frontend type-asserts for it so the
// sessions dialog can tell a real delete apart from hiding a session that
// still exists on the agent.
type SessionDeleteHost interface {
	// SessionDeleteCapabilities reports whether the agent handles
	// session/delete. When false, deleting closes the agent session when
	// possible and hides it locally, but the agent keeps the session.
	SessionDeleteCapabilities() bool
}

// SessionDeleteCapabilities implements [SessionDeleteHost].
func (w *ACPWorkspace) SessionDeleteCapabilities() bool {
	return w.caps.DeleteSession
}
