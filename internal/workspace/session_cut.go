package workspace

import (
	"context"
	"fmt"

	"github.com/charmbracelet/crush/internal/session"
)

// SessionCutHost is the optional capability for workspaces whose agent can
// cut a session at a user-message boundary. Standard ACP has no fork-at-seq
// or rewind method, so ACPWorkspace reports CanCutSession as false and
// returns ErrACPUnsupported; a bridge or plugin that can cut a session (for
// example DSH's turn/sequence-aware backend) implements this interface
// explicitly.
//
// The anchor is the ID of a user message in the source session.
// Implementations resolve that message ID to their agent's own turn or
// sequence boundary. Both operations create a new session and leave the
// source session untouched.
type SessionCutHost interface {
	// CanCutSession reports whether the connected agent/workspace can fork
	// or rewind a session at a user-message boundary.
	CanCutSession() bool

	// ForkSessionFrom creates a new session containing the source
	// session's history through messageID inclusive, so the selected user
	// prompt and everything before it are kept. The returned session is
	// the new branch; the source session is unchanged.
	ForkSessionFrom(ctx context.Context, sessionID, messageID string) (session.Session, error)

	// RewindSessionTo creates a new branch session from the source
	// session's history before messageID: the selected user message's
	// turn and everything after it are dropped. The returned session is
	// the new branch and the returned string is the selected user prompt
	// text to put back into the composer for editing. The source session
	// is unchanged.
	RewindSessionTo(ctx context.Context, sessionID, messageID string) (session.Session, string, error)
}

// CanCutSession implements [SessionCutHost]. It reports true when the active
// sideband connection negotiated the ready session-cut feature with usable
// services. Standard ACP has no fork-at-seq or rewind operation, so without
// that sideband feature this honestly reports false.
func (w *ACPWorkspace) CanCutSession() bool {
	return w.SidebandSessionCutAvailable()
}

// ForkSessionFrom implements [SessionCutHost] through sideband sessions.cut
// in fork mode. Standard ACP has no fork-at-message operation, so when the
// sideband feature is unavailable no local approximation is invented.
func (w *ACPWorkspace) ForkSessionFrom(ctx context.Context, sessionID, messageID string) (session.Session, error) {
	result, err := w.cutSession(ctx, sessionID, messageID, sidebandSessionCutModeFork)
	if err != nil {
		return session.Session{}, fmt.Errorf("fork session from message: %w", err)
	}
	return w.registerCutChild(sessionID, result, sidebandSessionCutModeFork), nil
}

// RewindSessionTo implements [SessionCutHost] through sideband sessions.cut
// in rewind mode. Standard ACP has no rewind operation, so when the sideband
// feature is unavailable no local approximation is invented.
func (w *ACPWorkspace) RewindSessionTo(ctx context.Context, sessionID, messageID string) (session.Session, string, error) {
	result, err := w.cutSession(ctx, sessionID, messageID, sidebandSessionCutModeRewind)
	if err != nil {
		return session.Session{}, "", fmt.Errorf("rewind session to message: %w", err)
	}
	return w.registerCutChild(sessionID, result, sidebandSessionCutModeRewind), result.Prompt, nil
}
