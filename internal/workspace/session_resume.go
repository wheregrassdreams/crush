package workspace

// SessionResumeHost is the optional capability for workspaces whose agent
// can reopen a session it lists. A frontend type-asserts for it so the
// sessions picker can tell whether choosing a row resumes it or only
// switches the local view.
type SessionResumeHost interface {
	// SessionResumeCapabilities reports whether the agent can replay a
	// session's transcript (load) or reattach without replay (resume).
	SessionResumeCapabilities() (load, resume bool)
}

// SessionResumeCapabilities implements [SessionResumeHost].
func (w *ACPWorkspace) SessionResumeCapabilities() (load, resume bool) {
	return w.caps.LoadSession, w.caps.ResumeSession
}
