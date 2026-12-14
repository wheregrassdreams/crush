package model

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// TestConfigOptionNoticeReportsStatusWarn checks that a stale remembered
// model/effort notice from the workspace becomes the non-blocking warning
// banner.
func TestConfigOptionNoticeReportsStatusWarn(t *testing.T) {
	t.Parallel()

	u := &UI{}
	cmd := u.handleConfigOptionNotice(workspace.ConfigOptionNotice{
		SessionID: "sess",
		Agent:     "mockagent@0.1.0",
		Message:   "Remembered setting for mockagent@0.1.0 was not applied: Model \"retired\" is no longer offered (using \"model-a\").",
	})
	require.NotNil(t, cmd)
	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok, "the notice reaches the status bar as an InfoMsg")
	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Contains(t, msg.Msg, "not applied")
	require.Contains(t, msg.Msg, "model-a")

	require.Nil(t, u.handleConfigOptionNotice(workspace.ConfigOptionNotice{}),
		"an empty notice is not shown")
}
