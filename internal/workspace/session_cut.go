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

// CanCutSession implements [SessionCutHost]. Standard ACP has no
// fork-at-seq or rewind operation, so this always reports false.
func (*ACPWorkspace) CanCutSession() bool {
	return false
}

// ForkSessionFrom implements [SessionCutHost] honestly: standard ACP cannot
// fork at a message boundary, so no local approximation is invented.
func (*ACPWorkspace) ForkSessionFrom(context.Context, string, string) (session.Session, error) {
	return session.Session{}, fmt.Errorf("fork session from message: %w", ErrACPUnsupported)
}

// RewindSessionTo implements [SessionCutHost] honestly: standard ACP cannot
// rewind or truncate a session on the agent, so no local approximation is
// invented.
func (*ACPWorkspace) RewindSessionTo(context.Context, string, string) (session.Session, string, error) {
	return session.Session{}, "", fmt.Errorf("rewind session to message: %w", ErrACPUnsupported)
}
