package model

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

// infoWorkspace adds the client-command surface to the minimal UI test
// workspace: a transcript, a model label, a usage snapshot, and a local
// title store.
type infoWorkspace struct {
	testWorkspace
	messages      []message.Message
	usage         workspace.SessionUsage
	usageReported bool
	saved         session.Session
}

func (w *infoWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	return w.messages, nil
}

func (w *infoWorkspace) AgentModel() workspace.AgentModel {
	return workspace.AgentModel{
		Agent:    "mockagent",
		Name:     "GLM 5.3 Flash",
		ModelCfg: workspace.ModelCfg{Model: "zcode/GLM-5.3-Flash"},
	}
}

func (w *infoWorkspace) SaveSession(_ context.Context, sess session.Session) (session.Session, error) {
	w.saved = sess
	return sess, nil
}

func (w *infoWorkspace) Usage(string) (workspace.SessionUsage, bool) {
	return w.usage, w.usageReported
}

func newInfoUI(t *testing.T) (*UI, *infoWorkspace) {
	t.Helper()
	u := newTestUI()
	ws := &infoWorkspace{testWorkspace: testWorkspace{cfg: &config.Config{}}}
	u.com.Workspace = ws
	u.session = &session.Session{ID: "sess-1", Title: "Demo session"}
	return u, ws
}

func TestSessionStatusInfo(t *testing.T) {
	t.Parallel()

	u, ws := newInfoUI(t)
	ws.messages = []message.Message{
		{ID: "u1", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}},
		{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "hello"}}},
	}
	u.mode = uiInputModePlan
	u.permModeCache.set(permission.PermissionModeYolo)

	msg, ok := u.sessionStatusInfo()().(infoDialogMsg)
	require.True(t, ok)
	require.Equal(t, "Session Status", msg.title)
	require.Contains(t, msg.body, "sess-1")
	require.Contains(t, msg.body, "Demo session")
	require.Contains(t, msg.body, "mockagent")
	require.Contains(t, msg.body, "GLM 5.3 Flash (zcode/GLM-5.3-Flash)")
	require.Contains(t, msg.body, "plan (yolo)")
	require.Contains(t, msg.body, "/tmp/crush-test")
	require.Contains(t, msg.body, "Messages:  2")
}

func TestSessionStatusInfoWithoutSession(t *testing.T) {
	t.Parallel()

	u, _ := newInfoUI(t)
	u.session = nil
	msg := u.sessionStatusInfo()().(infoDialogMsg)
	require.Equal(t, "No active session.", msg.body)
}

func TestUsageInfoReportsACPUsage(t *testing.T) {
	t.Parallel()

	u, ws := newInfoUI(t)
	ws.usage = workspace.SessionUsage{Used: 1234, Size: 200000, Cost: 0.0123, Currency: "USD"}
	ws.usageReported = true

	msg := u.usageInfo()().(infoDialogMsg)
	require.Equal(t, "Token Usage", msg.title)
	require.Contains(t, msg.body, "1.2K / 200.0K tokens")
	require.Contains(t, msg.body, "(0.6%)")
	require.Contains(t, msg.body, "Cost: 0.0123 USD")
}

func TestUsageInfoWithoutReports(t *testing.T) {
	t.Parallel()

	u, _ := newInfoUI(t)
	msg := u.usageInfo()().(infoDialogMsg)
	require.Equal(t, "The agent does not report usage.", msg.body)
}

func TestUsageInfoFallsBackToSessionTotals(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.session = &session.Session{ID: "s1", PromptTokens: 3000, CompletionTokens: 500, Cost: 0.5}

	msg := u.usageInfo()().(infoDialogMsg)
	require.Contains(t, msg.body, "Context: 3.5K tokens")
	require.Contains(t, msg.body, "Cost: 0.5")
}

func TestCopyLastResponsePicksLatestAssistant(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	first := &message.Message{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "first"}}}
	second := &message.Message{ID: "a2", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "second"}}}
	u.chat.AppendMessages(
		chat.NewAssistantMessageItem(u.com.Styles, first),
		chat.NewAssistantMessageItem(u.com.Styles, second),
	)

	last := u.chat.LastAssistantMessage()
	require.NotNil(t, last)
	require.Equal(t, "second", last.Content().Text)
}

func TestCopyLastResponseWithoutReply(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	msg, ok := u.copyLastResponse()().(util.InfoMsg)
	require.True(t, ok)
	require.Contains(t, msg.Msg, "No assistant response")
}

func TestRenameSessionSavesTitle(t *testing.T) {
	t.Parallel()

	u, ws := newInfoUI(t)
	cmd := u.renameSession("Renamed")
	require.NotNil(t, cmd)

	msg, ok := cmd().(sessionRenamedMsg)
	require.True(t, ok)
	require.Equal(t, "Renamed", msg.session.Title)
	require.Equal(t, "Renamed", ws.saved.Title)
	require.Equal(t, "sess-1", ws.saved.ID)
}

func TestFormatTranscript(t *testing.T) {
	t.Parallel()

	sess := session.Session{ID: "sess-1", Title: "Demo"}
	model := workspace.AgentModel{Agent: "mockagent", Name: "GLM 5.3 Flash"}
	msgs := []message.Message{
		{ID: "u1", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "please look"}}},
		{ID: "u2", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hidden", Hidden: true}}},
		{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "looking now"},
			message.ToolCall{ID: "c1", Name: "grep", Input: `{"pattern":"x"}`},
			message.ToolResult{Name: "grep", Content: "line one\nline two"},
		}},
	}

	text := formatTranscript(sess, model, "/tmp/work", msgs)
	require.Contains(t, text, "# Demo")
	require.Contains(t, text, "- Session: sess-1")
	require.Contains(t, text, "- Agent: mockagent")
	require.Contains(t, text, "- Model: GLM 5.3 Flash")
	require.Contains(t, text, "- Directory: /tmp/work")
	require.Contains(t, text, "## User\n\nplease look")
	require.NotContains(t, text, "hidden")
	require.Contains(t, text, "## Assistant\n\nlooking now")
	require.Contains(t, text, "### Tool: grep")
	require.Contains(t, text, `{"pattern":"x"}`)
	require.Contains(t, text, "**Result** (`grep`): line one line two")
}

func TestWriteTranscript(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path, err := writeTranscript(dir, "", "# Transcript\n")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(path, dir))
	require.Contains(t, path, "crush-transcript-")
	require.True(t, strings.HasSuffix(path, ".md"))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "# Transcript\n", string(content))

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestWriteTranscriptFallsBackToDataDir(t *testing.T) {
	t.Parallel()

	missing := t.TempDir() + "/does-not-exist"
	fallback := t.TempDir()
	path, err := writeTranscript(missing, fallback, "body")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(path, fallback))
}
