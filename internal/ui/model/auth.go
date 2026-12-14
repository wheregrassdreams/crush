package model

import (
	"context"
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// authenticate runs one authentication method agent-side. The dialog stays
// open with a loading state and can cancel the UI wait with Esc; the ACP
// request itself has no cancel, so the timeout still bounds a hung agent.
func (m *UI) authenticate(methodID string) tea.Cmd {
	host, ok := m.com.Workspace.(workspace.AuthHost)
	if !ok {
		return util.ReportError(errors.New("the connected agent does not support authentication"))
	}
	if m.authInFlight {
		return util.ReportInfo("Authentication already in progress…")
	}
	m.authGen++
	gen := m.authGen
	m.authInFlight = true
	m.authMethodID = methodID
	ctx, cancel := context.WithTimeout(context.Background(), authTimeout)
	m.authCancel = cancel

	var spinnerCmd tea.Cmd
	if a, ok := m.dialog.Dialog(dialog.AuthID).(*dialog.Auth); ok {
		spinnerCmd = a.BeginAuth(methodID)
	}
	return tea.Batch(spinnerCmd, func() tea.Msg {
		err := host.Authenticate(ctx, methodID)
		return authDoneMsg{methodID: methodID, gen: gen, err: err}
	})
}

// cancelAuth stops waiting for an in-flight authenticate from the UI and
// dismisses the dialog. Late authDoneMsg results are discarded by authGen.
func (m *UI) cancelAuth() tea.Cmd {
	m.authGen++
	if m.authCancel != nil {
		m.authCancel()
		m.authCancel = nil
	}
	m.authInFlight = false
	m.authMethodID = ""
	m.dialog.CloseDialog(dialog.AuthID)
	// A request that was waiting on auth stays dropped; any composer draft
	// was never cleared.
	if m.pendingSessionAction != nil {
		m.pendingSessionAction = nil
	}
	return util.ReportInfo("Authentication canceled")
}

// retryAfterAuth resumes the session creation or prompt that was waiting on
// authentication.
func (m *UI) retryAfterAuth() tea.Cmd {
	action := m.pendingSessionAction
	if action == nil {
		return nil
	}
	if action.sessionID != "" {
		m.pendingSessionAction = nil
		if m.currentSessionID() != action.sessionID {
			return util.ReportWarn("Authentication complete, but the session changed; retry the prompt manually.")
		}
		return m.sendMessageInternal(action.prompt, action.hidden, action.attachments...)
	}
	// Creation (and its continuation) is retried from the stored action.
	return m.startSessionCreation(action)
}

// openAuthDialog opens the authentication picker when the agent advertised
// methods. It reports whether a dialog was opened.
func (m *UI) openAuthDialog() bool {
	return m.openAuthDialogWithNotice("")
}

// openAuthDialogWithNotice opens the auth picker with an explanatory notice.
func (m *UI) openAuthDialogWithNotice(notice string) bool {
	host, ok := m.com.Workspace.(workspace.AuthHost)
	if !ok {
		return false
	}
	methods := host.AuthMethods()
	if len(methods) == 0 {
		return false
	}
	if d := m.dialog.Dialog(dialog.AuthID); d != nil {
		if a, ok := d.(*dialog.Auth); ok && notice != "" {
			a.SetNotice(notice)
		}
		m.dialog.BringToFront(dialog.AuthID)
		return true
	}
	a := dialog.NewAuth(m.com, methods)
	if notice != "" {
		a.SetNotice(notice)
	}
	m.dialog.OpenDialog(a)
	return true
}

// isAuthRequiredMessage reports whether a sanitized RunComplete error text
// says the agent requires authentication. RunComplete carries a string, not
// the typed error, so both the ACP code and the human message are matched.
func isAuthRequiredMessage(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	lower := strings.ToLower(text)
	return strings.Contains(lower, "authentication required") ||
		strings.Contains(lower, "auth required") ||
		strings.Contains(lower, "-32000")
}

// handleRunCompleteError reacts to a terminal turn failure. An auth-required
// failure opens the auth dialog for the current session and remembers the
// prompt so it can be sent again after authenticating.
func (m *UI) handleRunCompleteError(rc workspace.RunComplete) []tea.Cmd {
	if rc.Error == "" || rc.Cancelled {
		return nil
	}
	if rc.SessionID == m.currentSessionID() && isAuthRequiredMessage(rc.Error) && m.openAuthDialogWithNotice("Authentication required to continue.") {
		if last := m.lastSent[rc.SessionID]; last != nil {
			action := *last
			action.sessionID = rc.SessionID
			m.pendingSessionAction = &action
		}
		return nil
	}
	return nil
}
