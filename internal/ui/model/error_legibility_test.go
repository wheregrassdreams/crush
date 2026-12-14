package model

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestStatusErrorDefaultTTLIsLonger(t *testing.T) {
	t.Parallel()
	require.Greater(t, statusTTL(util.InfoMsg{Type: util.InfoTypeError}), DefaultStatusTTL)
	require.Greater(t, statusTTL(util.InfoMsg{Type: util.InfoTypeWarn}), DefaultStatusTTL)
	require.Equal(t, DefaultStatusTTL, statusTTL(util.InfoMsg{Type: util.InfoTypeInfo}))
	require.Equal(t, time.Second, statusTTL(util.InfoMsg{Type: util.InfoTypeError, TTL: time.Second}))
}

func TestStatusSanitizesAndClampsLongMultilineErrors(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.status = NewStatus(u.com, nil)
	u.status.SetHideHelp(true)
	long := "provider failed\x1b[31m badly\x00\nsecond line " + strings.Repeat("x", 300)
	u.status.Show(util.InfoMsg{Type: util.InfoTypeError, Msg: long})

	scr := uv.NewScreenBuffer(36, 3)
	u.status.Draw(scr, uv.Rect(0, 0, 36, 3))
	plain := ansi.Strip(scr.Render())
	require.NotContains(t, plain, "\x1b")
	require.NotContains(t, plain, "\x00")
	require.Contains(t, plain, "provider failed")
	require.True(t, u.status.CanExpand(), "an error notice can be expanded to its detail view")
	for _, line := range strings.Split(plain, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), 36)
	}

	// The detail view carries the sanitized multiline full message.
	cmd := u.clickStatusNotice()
	require.NotNil(t, cmd)
	msg, ok := cmd().(infoDialogMsg)
	require.True(t, ok)
	require.Equal(t, "Error Details", msg.title)
	require.Contains(t, msg.body, "second line")
	require.Contains(t, msg.body, "\n")
	require.NotContains(t, msg.body, "\x1b")
	require.Len(t, msg.body, len(util.SanitizeText(long)))
}

func TestNoticeItemSanitizesControlCharacters(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	item := chat.NewNoticeItem(u.com.Styles, "bad\x1b[31m <control>\x07 "+strings.Repeat("y", 200))
	require.NotContains(t, item.BlockText(), "\x1b")
	require.NotContains(t, item.BlockText(), "\x07")
	rendered := item.Render(30)
	plain := ansi.Strip(rendered)
	require.NotContains(t, plain, "\x1b")
	require.NotContains(t, plain, "\x07")
	require.Contains(t, plain, "bad <control>")
	for _, line := range strings.Split(plain, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(line, " ")), 30)
	}
}

func TestRunCompleteErrorFallbackNoticeAndRetry(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	// Give the UI an active session so sendMessage records lastSent.
	u.session = sessionForTest("s1")
	u.agentReady = true

	sendCmd := u.sendMessage("hello")
	require.NotNil(t, sendCmd)
	for _, leaf := range batchLeaves(sendCmd) {
		_ = leaf()
	}
	require.Equal(t, []string{"hello"}, ws.runPrompts)
	require.True(t, hasPending(u))

	_, cmds := u.Update(pubsub.Event[workspace.RunComplete]{
		Type: pubsub.UpdatedEvent,
		Payload: workspace.RunComplete{
			SessionID: "s1",
			Error:     "load session timed out after 30s\x1b[31m",
		},
	})
	require.False(t, hasPending(u), "a pre-turn failure leaves no pending placeholder")
	require.NotNil(t, u.turnRetry)
	require.Equal(t, "hello", u.turnRetry.prompt)

	var notice *chat.NoticeItem
	for i := range u.chat.Len() {
		if n, ok := u.chat.MessageItemAt(i).(*chat.NoticeItem); ok {
			notice = n
		}
	}
	require.NotNil(t, notice, "the error is surfaced in the transcript")
	text := notice.BlockText()
	require.Contains(t, text, "Turn failed")
	require.Contains(t, text, "load session timed out")
	require.Contains(t, text, "press Enter to retry")
	require.NotContains(t, text, "\x1b[31m")

	// The status bar also surfaces the failure.
	for _, leaf := range batchLeaves(cmds) {
		if info, ok := leaf().(util.InfoMsg); ok {
			_, _ = u.Update(info)
		}
	}
	require.Equal(t, util.InfoTypeError, u.status.CurrentMsg().Type)
	require.Contains(t, u.status.CurrentMsg().Msg, "Turn failed")

	// Enter on the empty composer retries the failed turn.
	retryCmd := pressEnter(t, u)
	for _, leaf := range batchLeaves(retryCmd) {
		_ = leaf()
	}
	require.Equal(t, []string{"hello", "hello"}, ws.runPrompts)
	require.Nil(t, u.turnRetry)
}

func TestRunCompleteErrorWithoutFinishAddsFallbackNotice(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.session = sessionForTest("s1")
	u.agentReady = true

	_, cmds := u.Update(pubsub.Event[workspace.RunComplete]{
		Type:    pubsub.UpdatedEvent,
		Payload: workspace.RunComplete{SessionID: "s1", Error: "provider refused"},
	})
	var notice *chat.NoticeItem
	for i := range u.chat.Len() {
		if n, ok := u.chat.MessageItemAt(i).(*chat.NoticeItem); ok {
			notice = n
		}
	}
	require.NotNil(t, notice)
	require.Contains(t, notice.BlockText(), "provider refused")
	require.NotNil(t, cmds)
}

func TestStatusClickOpensDetailDialog(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	u.status.SetHideHelp(true)
	u.status.Show(util.InfoMsg{Type: util.InfoTypeError, Msg: "line one\nline two"})
	u.status.Draw(uv.NewScreenBuffer(80, 3), uv.Rect(0, 0, 80, 3))
	// Sanity: the detail command is an info dialog action that Update opens.
	cmd := u.clickStatusNotice()
	require.NotNil(t, cmd)
	_, openCmd := u.Update(cmd())
	require.NotNil(t, openCmd)
	for _, leaf := range batchLeaves(openCmd) {
		_ = leaf()
	}
	d, ok := u.dialog.Dialog(dialog.InfoID).(*dialog.Info)
	require.True(t, ok)
	require.Equal(t, "Error Details", d.Title())
	require.Contains(t, d.Body(), "line one")
	require.Contains(t, d.Body(), "line two")
}

func TestRunCompleteErrorWithErrorFinishDoesNotDuplicateStatus(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	msg := message.Message{
		ID:        "a1",
		Role:      message.Assistant,
		SessionID: "s1",
		Parts: []message.ContentPart{
			message.Finish{Reason: message.FinishReasonError, Message: "provider failed"},
		},
	}
	u.appendSessionMessage(msg)
	_, cmds := u.Update(pubsub.Event[workspace.RunComplete]{
		Type:    pubsub.UpdatedEvent,
		Payload: workspace.RunComplete{SessionID: "s1", Error: "provider failed"},
	})
	for _, leaf := range batchLeaves(cmds) {
		if info, ok := leaf().(util.InfoMsg); ok {
			_, _ = u.Update(info)
		}
	}
	require.True(t, u.hasErrorFinishInTranscript())
	require.True(t, u.status.CurrentMsg().IsEmpty(),
		"the Finish banner is already the visible error surface; no duplicate status toast")
}

func TestStatusErrorFormatsJSONPayload(t *testing.T) {
	t.Parallel()

	err := errors.New(`new session: {"code":-32603,"message":"Internal error","data":{"error":"no adapter registered"}}`)
	msg := util.NewErrorMsg(err)
	require.NotContains(t, msg.Msg, "{")
	require.Contains(t, msg.Msg, "Internal error")
	require.Contains(t, msg.Msg, "no adapter registered")
}

func TestErrorFinishRendersBanner(t *testing.T) {
	ws := &lifecycleWorkspace{countingWorkspace: &countingWorkspace{ready: true}}
	u := newLifecycleUI(t, ws)
	msg := message.Message{
		ID:        "a1",
		Role:      message.Assistant,
		SessionID: "s1",
		Parts: []message.ContentPart{
			message.Finish{Reason: message.FinishReasonError, Message: "provider failed"},
		},
	}
	u.appendSessionMessage(msg)

	item, ok := u.chat.MessageItem("a1").(*chat.AssistantMessageItem)
	require.True(t, ok)
	require.True(t, item.Message().IsFinished())
	require.False(t, item.Spinning(), "a failed turn must not leave a ghost spinner")
	out := ansi.Strip(item.Render(100))
	require.Contains(t, out, "ERROR")
	require.Contains(t, out, "provider failed")
}
