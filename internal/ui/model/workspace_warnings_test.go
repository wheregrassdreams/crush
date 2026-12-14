package model

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

func collectNoticeTexts(u *UI) []string {
	var texts []string
	if u.chat == nil {
		return nil
	}
	for i := 0; i < u.chat.Len(); i++ {
		if item, ok := u.chat.MessageItemAt(i).(*chat.NoticeItem); ok {
			texts = append(texts, item.BlockText())
		}
	}
	return texts
}

func collectInfoMsgs(t *testing.T, cmds []tea.Cmd) []util.InfoMsg {
	t.Helper()
	var infos []util.InfoMsg
	for _, cmd := range cmds {
		for _, leaf := range batchLeaves(cmd) {
			if info, ok := leaf().(util.InfoMsg); ok {
				infos = append(infos, info)
			}
		}
	}
	return infos
}

func TestAgentExitedShowsPersistentNoticeAndClearsReady(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = sessionForTest("s1")
	u.agentReady = true
	u.pending = pendingTurn{sessionID: "s1"}

	cmds := u.handleAgentExited(workspace.AgentExited{
		Err:        errors.New("exit status 1"),
		StderrTail: []string{"stack line"},
	})

	texts := collectNoticeTexts(u)
	require.Len(t, texts, 1, "the exit is kept as a transcript notice")
	require.Contains(t, texts[0], "agent exited: exit status 1")
	require.Contains(t, texts[0], "Start a new crush session")
	require.Contains(t, texts[0], "Agent stderr: stack line")
	require.False(t, u.agentReady, "the memoized ready state must be false")
	require.Empty(t, u.pending.sessionID, "the pending turn is cleared")

	infos := collectInfoMsgs(t, cmds)
	require.NotEmpty(t, infos)
	var found bool
	for _, info := range infos {
		if info.Type == util.InfoTypeError && strings.Contains(info.Msg, "agent exited") {
			found = true
		}
	}
	require.True(t, found, "the status bar receives an error notice")
}

func TestSessionWarningNoticeQueuedUntilSessionLoads(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}

	cmds := u.handleSessionWarning(workspace.SessionWarning{
		SessionID: "s1",
		Message:   "mcp \"missing\": command not found on PATH; server not sent",
		Notice:    true,
	})
	infos := collectInfoMsgs(t, cmds)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "not found on PATH")
	require.Empty(t, collectNoticeTexts(u), "no transcript is on screen yet")

	u.session = sessionForTest("s1")
	u.flushPendingSessionNotices("s1")
	texts := collectNoticeTexts(u)
	require.Len(t, texts, 1)
	require.Contains(t, texts[0], "not found on PATH")

	// Once the session is active, warnings append immediately.
	cmds = u.handleSessionWarning(workspace.SessionWarning{
		SessionID: "s1",
		Message:   "second warning",
		Notice:    true,
	})
	require.Len(t, collectInfoMsgs(t, cmds), 1)
	texts = collectNoticeTexts(u)
	require.Len(t, texts, 2)
	require.Contains(t, texts[1], "second warning")

	require.Nil(t, u.handleSessionWarning(workspace.SessionWarning{}),
		"an empty warning is ignored")
}

type exitedAgentWorkspace struct {
	*testWorkspace
}

func (w *exitedAgentWorkspace) AgentReadyErr() error {
	return errors.New("lost connection to the crush server: agent exited: exit status 1")
}

func TestPromptAfterAgentExitFailsVisibly(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &exitedAgentWorkspace{&testWorkspace{cfg: &config.Config{}}}
	cmd := u.sendMessageInternal("hello", false)
	infos := collectInfoMsgs(t, []tea.Cmd{cmd})
	require.NotEmpty(t, infos)
	require.Equal(t, util.InfoTypeError, infos[0].Type)
	require.Contains(t, infos[0].Msg, "agent exited")
}

func TestPermissionModeWarningRevertsCachedMode(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.permModeCache.set(permission.PermissionModeYolo)

	cmds := u.handlePermissionModeWarning(workspace.PermissionModeWarning{
		Requested: permission.PermissionModeSysadmin,
		Kept:      permission.PermissionModeNormal,
		Message:   "Could not switch the agent to Sysadmin mode: rejected. Still in Normal mode.",
	})
	require.Equal(t, permission.PermissionModeNormal, u.permModeCached(),
		"the cached badge mode reverts to the mode the agent kept")
	infos := collectInfoMsgs(t, cmds)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "Still in Normal mode")
}
