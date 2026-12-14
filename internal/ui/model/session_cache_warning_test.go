package model

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// TestSessionCacheWarningReportsStatusWarn checks that a contended cache
// warning from the workspace becomes the user-visible warning banner.
func TestSessionCacheWarningReportsStatusWarn(t *testing.T) {
	t.Parallel()

	u := &UI{}
	cmd := u.handleSessionCacheWarning(workspace.SessionCacheWarning{
		SessionID: "sess",
		Message:   "This session is open in another window; transcript saving is read-only here.",
	})
	require.NotNil(t, cmd)
	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok, "the warning reaches the status bar as an InfoMsg")
	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Contains(t, msg.Msg, "read-only")
	require.Contains(t, msg.Msg, "another window")

	require.Nil(t, u.handleSessionCacheWarning(workspace.SessionCacheWarning{}),
		"an empty warning is not shown")
}
