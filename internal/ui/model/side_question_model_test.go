package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

func typePanelText(t *testing.T, u *UI, text string) {
	t.Helper()
	for _, r := range text {
		_, _ = u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func submitBtwPanelQuestion(t *testing.T, u *UI, text string) tea.Cmd {
	t.Helper()
	typePanelText(t, u, text)
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return cmd
}

func runSideCmds(t *testing.T, u *UI, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	msgs := collectCmdMsgs(t, cmd)
	for _, msg := range msgs {
		switch msg.(type) {
		case sideQuestionResultMsg, sideQuestionCancelMsg, util.InfoMsg, recapGenerateMsg, sessionRenamedMsg:
			_, _ = u.Update(msg)
		}
	}
	return msgs
}

// useBtwOverlayTestSize forces the compact layout so the historical overlay
// tests keep exercising the narrow fallback. Wide dock tests live in
// btw_dock_test.go.
func useBtwOverlayTestSize(u *UI) {
	u.width, u.height = 100, 30
	u.updateLayoutAndSize()
}

func TestNativeBtwPaletteTypedSlashAskFollowupInsertCopyReset(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, true)
	useBtwOverlayTestSize(u)
	ws.agentBusy = true
	ws.merged = []workspace.AgentCommand{{Name: "btw", Description: "agent side question"}}
	ws.sideband = ws.merged
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return fmt.Sprintf("answer %d", len(ws.btwAskCalls)), nil
	}

	// Palette lists the native feature and hides a colliding agent /btw row.
	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "Side Question")
	require.Contains(t, rendered, "BTW")
	require.NotContains(t, rendered, "/btw")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

	// Typed /btw <question> opens the panel and submits the question without
	// touching the main prompt, queue, or agent command path.
	u.textarea.SetValue("/btw What changed?")
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	sd, ok := u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	require.True(t, ok)
	require.True(t, sd.Loading())
	require.Empty(t, u.textarea.Value())
	require.Empty(t, ws.executeCalls)
	require.Empty(t, ws.runPrompts)
	require.Empty(t, ws.btwAskCalls, "Update must not call the host synchronously")
	require.True(t, ws.agentBusy, "side questions do not disturb a busy main turn")

	runSideCmds(t, u, cmd)
	require.Len(t, ws.btwAskCalls, 1)
	call := ws.btwAskCalls[0]
	require.Equal(t, "s1", call.sessionID)
	require.Equal(t, "What changed?", call.question)
	require.NotEmpty(t, call.requestID)
	require.Empty(t, call.history)
	require.False(t, call.deadline.IsZero())
	require.Greater(t, time.Until(call.deadline), time.Minute)
	require.False(t, sd.Loading())
	require.Len(t, sd.Turns(), 1)
	require.Equal(t, "answer 1", sd.LatestAnswer())
	require.Empty(t, ws.runPrompts)
	require.Empty(t, ws.executeCalls)
	require.Zero(t, u.chat.Len(), "side question never becomes a transcript message")
	require.True(t, ws.agentBusy)

	// Four follow-ups carry the last completed pairs as history; on the fifth
	// total ask the history holds the previous four pairs.
	for i := 0; i < 4; i++ {
		cmd = submitBtwPanelQuestion(t, u, fmt.Sprintf("follow-up %d", i+1))
		require.True(t, sd.Loading())
		runSideCmds(t, u, cmd)
		require.False(t, sd.Loading())
	}
	require.Len(t, ws.btwAskCalls, 5)
	history := ws.btwAskCalls[4].history
	require.Len(t, history, 4)
	require.Equal(t, "What changed?", history[0].Question)
	require.Equal(t, "answer 1", history[0].Answer)
	require.Equal(t, "follow-up 3", history[3].Question)
	require.Equal(t, "answer 4", history[3].Answer)

	// Large answers trim the follow-up history to the 24000 character budget.
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return strings.Repeat("z", 9000), nil
	}
	for i := 0; i < 4; i++ {
		cmd = submitBtwPanelQuestion(t, u, "long answer please")
		runSideCmds(t, u, cmd)
	}
	cmd = submitBtwPanelQuestion(t, u, "after long answers")
	runSideCmds(t, u, cmd)
	last := ws.btwAskCalls[len(ws.btwAskCalls)-1]
	require.LessOrEqual(t, len(last.history), 4)
	require.NotEmpty(t, last.history)
	total := 0
	for _, turn := range last.history {
		total += len([]rune(turn.Question)) + len([]rune(turn.Answer))
	}
	require.LessOrEqual(t, total, 24000)

	// Copy keeps the panel open; insert writes into the main composer at the
	// caret without sending and closes the panel.
	latest := sd.LatestAnswer()
	_, copyCmd := u.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	require.NotNil(t, copyCmd)
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))

	u.textarea.SetValue("draft: ")
	u.textarea.MoveToEnd()
	_, insertCmd := u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	feedRecapCmds(t, u, insertCmd)
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.Equal(t, "draft: "+latest, u.textarea.Value())
	require.Equal(t, uiFocusEditor, u.focus)
	require.Empty(t, ws.runPrompts, "insert must not auto-send the answer")
	require.Empty(t, ws.executeCalls)

	// The thread persists per session in UI memory across close/reopen.
	u.textarea.SetValue("/btw")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	sd = u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	require.False(t, sd.Loading(), "/btw without a question only opens the panel")
	require.NotEmpty(t, sd.Turns())
	turnCount := len(sd.Turns())

	// Reset clears the thread and the per-session retained memory.
	_, _ = u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Empty(t, sd.Turns())
	require.Empty(t, u.btwThreads["s1"])
	require.NotZero(t, turnCount)

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
}

func TestBtwPanelCancelStaleResultAndSessionSwitch(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, true)
	useBtwOverlayTestSize(u)
	_ = u.openSideQuestionPanel("")
	sd := u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	cmd := submitBtwPanelQuestion(t, u, "Will this be canceled?")
	require.NotNil(t, cmd)
	require.True(t, sd.Loading())
	require.NotNil(t, u.btwInflight)
	requestID := u.btwInflight.requestID

	// ctrl+c cancels while in flight instead of opening the quit dialog.
	_, cancelCmd := u.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.False(t, u.dialog.ContainsDialog(dialog.QuitID), "ctrl+c must cancel, not quit")
	require.False(t, sd.Loading())
	require.Nil(t, u.btwInflight)
	require.Equal(t, "Will this be canceled?", sd.InputValue(), "cancel restores the question")
	require.NotNil(t, cancelCmd)
	require.Empty(t, ws.btwCancelCalls, "cancel call runs off Update")
	runSideCmds(t, u, cancelCmd)
	require.Len(t, ws.btwCancelCalls, 1)
	require.Equal(t, "s1", ws.btwCancelCalls[0].sessionID)
	require.Equal(t, requestID, ws.btwCancelCalls[0].requestID)

	// A late result for the canceled request is discarded.
	_, _ = u.Update(sideQuestionResultMsg{
		sessionID: "s1",
		requestID: requestID,
		question:  "Will this be canceled?",
		answer:    "late answer",
	})
	require.Empty(t, sd.Turns())
	require.False(t, sd.Loading())

	// Even running the original ask after cancel cannot revive the result.
	runSideCmds(t, u, cmd)
	require.Empty(t, sd.Turns())
	require.Empty(t, u.btwThreads["s1"])

	// Session switch closes the panel, cancels the in-flight request and
	// discards its late result.
	cmd = submitBtwPanelQuestion(t, u, "Another question")
	require.NotNil(t, cmd)
	requestID = u.btwInflight.requestID
	_, switchCmd := u.Update(loadSessionMsg{session: sessionForTest("s2"), messages: nil})
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.Nil(t, u.btwInflight)
	runSideCmds(t, u, switchCmd)
	require.NotEmpty(t, ws.btwCancelCalls)
	lastCancel := ws.btwCancelCalls[len(ws.btwCancelCalls)-1]
	require.Equal(t, "s1", lastCancel.sessionID)
	require.Equal(t, requestID, lastCancel.requestID)

	_, _ = u.Update(sideQuestionResultMsg{
		sessionID: "s1",
		requestID: requestID,
		question:  "Another question",
		answer:    "stale",
	})
	require.Empty(t, u.btwThreads["s1"])
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))

	// Closing the panel while a request is in flight also cancels it.
	u.session = sessionForTest("s1")
	_, _ = u.Update(loadSessionMsg{session: sessionForTest("s1"), messages: nil})
	_ = u.openSideQuestionPanel("")
	cmd = submitBtwPanelQuestion(t, u, "Close while waiting")
	require.NotNil(t, cmd)
	requestID = u.btwInflight.requestID
	u.View()
	_, closeCmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft}))
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.NotNil(t, closeCmd)
	runSideCmds(t, u, closeCmd)
	lastCancel = ws.btwCancelCalls[len(ws.btwCancelCalls)-1]
	require.Equal(t, requestID, lastCancel.requestID)
	_, _ = u.Update(sideQuestionResultMsg{
		sessionID: "s1",
		requestID: requestID,
		question:  "Close while waiting",
		answer:    "late",
	})
	require.Empty(t, u.btwThreads["s1"])
}

func TestBtwPanelErrorFocusIsolationAndMainNotifications(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, true)
	useBtwOverlayTestSize(u)
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "", &sideband.RPCError{
			Code:    sideband.CodeInvalidParams,
			Message: "question rejected",
			Data:    json.RawMessage(`{"code":"INVALID_PARAMS"}`),
		}
	}
	u.textarea.SetValue("draft stays")
	sd := dialog.NewSideQuestion(u.com, "s1", nil)
	u.dialog.OpenDialog(sd)
	typePanelText(t, u, "bad question")
	require.Equal(t, "draft stays", u.textarea.Value(), "panel typing must not touch the main composer")
	require.Equal(t, "bad question", sd.InputValue())
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runSideCmds(t, u, cmd)
	require.False(t, sd.Loading())
	require.NotEmpty(t, sd.Error())
	require.Contains(t, sd.Error(), "question rejected")
	require.Empty(t, sd.Turns())
	require.Equal(t, "bad question", sd.InputValue(), "failed question is restored")
	require.Empty(t, ws.runPrompts)
	require.Zero(t, u.chat.Len(), "errors stay in the panel, not the transcript")
	require.Equal(t, "draft stays", u.textarea.Value())

	// The main transcript has no local notice or assistant message for the
	// side-question error.
	require.Empty(t, collectNoticeTexts(u))

	// Main-turn events do not close the panel or clear its thread.
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "side answer", nil
	}
	cmd = submitBtwPanelQuestion(t, u, "works while busy")
	runSideCmds(t, u, cmd)
	require.Len(t, sd.Turns(), 1)
	_, _ = u.Update(pubsub.Event[workspace.RunComplete]{
		Type:    pubsub.CreatedEvent,
		Payload: workspace.RunComplete{SessionID: "s1"},
	})
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.Len(t, sd.Turns(), 1)

	// Narrow width draws within the screen.
	u.width, u.height = 24, 20
	u.updateLayoutAndSize()
	view := u.View()
	for _, line := range strings.Split(view.Content, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(ansi.Strip(line), " ")), u.width)
	}
}

func TestSideQuestionPaletteOpensPanel(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, true)
	useBtwOverlayTestSize(u)
	require.Nil(t, u.openCommandsDialog())
	for _, r := range "btw" {
		_, _ = u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = cmd
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	sd := u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	require.False(t, sd.Loading())
	require.Empty(t, ws.btwAskCalls)
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))
}

func TestBtwUnavailableAndEmptyQuestion(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, true)
	useBtwOverlayTestSize(u)
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "", errors.New("should not be called")
	}
	u.textarea.SetValue("/btw")
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	sd := u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	require.False(t, sd.Loading())
	require.Empty(t, ws.btwAskCalls)
	require.Empty(t, u.textarea.Value())
	_ = cmd
}
