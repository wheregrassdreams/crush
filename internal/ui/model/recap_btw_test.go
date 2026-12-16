package model

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/sideband"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/crush/internal/workspace"
)

type recapCall struct {
	sessionID string
	force     bool
	deadline  time.Time
}

type btwAskCall struct {
	sessionID string
	question  string
	requestID string
	history   []workspace.SideQuestionTurn
	deadline  time.Time
}

type btwCancelCall struct {
	sessionID string
	requestID string
	deadline  time.Time
}

type recapBtwWorkspace struct {
	sidebandCommandWorkspace
	recapAvailable        bool
	sideQuestionAvailable bool

	recapCalls     []recapCall
	recapFn        func(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error)
	btwAskCalls    []btwAskCall
	btwCancelCalls []btwCancelCall
	btwAskFn       func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error)
	btwCancelFn    func(ctx context.Context, sessionID, requestID string) (bool, error)
	savedSessions  []session.Session
}

func (w *recapBtwWorkspace) RecapAvailable() bool { return w.recapAvailable }

func (w *recapBtwWorkspace) GenerateRecap(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error) {
	call := recapCall{sessionID: sessionID, force: force}
	if deadline, ok := ctx.Deadline(); ok {
		call.deadline = deadline
	}
	w.recapCalls = append(w.recapCalls, call)
	if w.recapFn != nil {
		return w.recapFn(ctx, sessionID, force)
	}
	return workspace.RecapResult{Summary: "recap summary"}, nil
}

func (w *recapBtwWorkspace) SideQuestionAvailable() bool { return w.sideQuestionAvailable }

func (w *recapBtwWorkspace) AskSideQuestion(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
	call := btwAskCall{
		sessionID: sessionID,
		question:  question,
		requestID: requestID,
		history:   append([]workspace.SideQuestionTurn(nil), history...),
	}
	if deadline, ok := ctx.Deadline(); ok {
		call.deadline = deadline
	}
	w.btwAskCalls = append(w.btwAskCalls, call)
	if w.btwAskFn != nil {
		return w.btwAskFn(ctx, sessionID, question, history, requestID)
	}
	return "side answer", nil
}

func (w *recapBtwWorkspace) CancelSideQuestion(ctx context.Context, sessionID, requestID string) (bool, error) {
	call := btwCancelCall{sessionID: sessionID, requestID: requestID}
	if deadline, ok := ctx.Deadline(); ok {
		call.deadline = deadline
	}
	w.btwCancelCalls = append(w.btwCancelCalls, call)
	if w.btwCancelFn != nil {
		return w.btwCancelFn(ctx, sessionID, requestID)
	}
	return true, nil
}

func (w *recapBtwWorkspace) SaveSession(_ context.Context, sess session.Session) (session.Session, error) {
	w.savedSessions = append(w.savedSessions, sess)
	return sess, nil
}

func newRecapBtwUI(t *testing.T, recapAvail, btwAvail bool) (*UI, *recapBtwWorkspace) {
	t.Helper()
	ws := &recapBtwWorkspace{
		sidebandCommandWorkspace: sidebandCommandWorkspace{
			testWorkspace: testWorkspace{cfg: &config.Config{}, agentReady: true},
		},
		recapAvailable:        recapAvail,
		sideQuestionAvailable: btwAvail,
	}
	u := newSidebandCommandUI(ws)
	u.session = sessionForTest("s1")
	u.status = NewStatus(u.com, u)
	u.textarea.SetVirtualCursor(false)
	u.header = newHeader(u.com)
	u.updateLayoutAndSize()
	return u, ws
}

func collectCmdMsgs(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if batch, ok := msg.(tea.BatchMsg); ok {
			var out []tea.Msg
			for _, child := range batch {
				out = append(out, collectCmdMsgs(t, child)...)
			}
			return out
		}
		if msg == nil {
			return nil
		}
		return []tea.Msg{msg}
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out executing UI command")
		return nil
	}
}

func feedRecapCmds(t *testing.T, u *UI, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	msgs := collectCmdMsgs(t, cmd)
	for _, msg := range msgs {
		switch msg.(type) {
		case recapGenerateMsg, sideQuestionResultMsg, sideQuestionCancelMsg, util.InfoMsg, sessionRenamedMsg:
			_, next := u.Update(msg)
			_ = next
		}
	}
	return msgs
}

func recapMessages(sessionID string) []message.Message {
	text := func(s string) []message.ContentPart {
		return []message.ContentPart{message.TextContent{Text: s}}
	}
	return []message.Message{
		{ID: "u1-" + sessionID, Role: message.User, SessionID: sessionID, Parts: text("first question")},
		{ID: "a1-" + sessionID, Role: message.Assistant, SessionID: sessionID, Parts: text("first answer")},
		{ID: "u2-" + sessionID, Role: message.User, SessionID: sessionID, Parts: text("second question")},
		{ID: "a2-" + sessionID, Role: message.Assistant, SessionID: sessionID, Parts: text("second answer")},
	}
}

func boolPtr(v bool) *bool { return &v }

func TestNativeRecapPaletteTypedSlashTitleCopyClose(t *testing.T) {
	u, ws := newRecapBtwUI(t, true, true)
	ws.recapFn = func(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error) {
		return workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"}, nil
	}
	ws.merged = []workspace.AgentCommand{{Name: "recap"}, {Name: "btw"}}
	ws.sideband = []workspace.AgentCommand{{Name: "recap"}, {Name: "btw"}}

	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.Contains(t, rendered, "Recap Session")
	require.Contains(t, rendered, "Side Question")
	require.Contains(t, rendered, "BTW")
	require.NotContains(t, rendered, "/recap", "native feature replaces an agent /recap row")
	require.NotContains(t, rendered, "/btw", "native feature replaces an agent /btw row")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))

	// Typed /recap is intercepted before agent/sideband commands.
	u.textarea.SetValue("/recap")
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.RecapID))
	rd, ok := u.dialog.Dialog(dialog.RecapID).(*dialog.Recap)
	require.True(t, ok)
	require.True(t, rd.Loading())
	require.Empty(t, u.textarea.Value(), "the slash line clears from the composer")
	require.Empty(t, ws.executeCalls, "native alias must not execute an agent command")
	require.Empty(t, ws.runPrompts, "native alias must not send a prompt")
	require.Empty(t, ws.recapCalls, "Update must not call the host synchronously")

	feedRecapCmds(t, u, cmd)
	require.Len(t, ws.recapCalls, 1)
	require.Equal(t, "s1", ws.recapCalls[0].sessionID)
	require.True(t, ws.recapCalls[0].force)
	require.False(t, ws.recapCalls[0].deadline.IsZero())
	require.Greater(t, time.Until(ws.recapCalls[0].deadline), time.Minute)
	require.Equal(t, "We fixed the parser.", rd.Summary())
	require.Equal(t, "Parser fixes", rd.SuggestedTitle())
	require.False(t, rd.Loading())

	// Copy summary keeps the dialog open and returns a clipboard command.
	_, copyCmd := u.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	require.NotNil(t, copyCmd)
	require.True(t, u.dialog.ContainsDialog(dialog.RecapID))

	// Applying the title goes through the existing rename path and updates
	// the UI optimistically without auto-renaming before activation.
	require.Empty(t, ws.savedSessions)
	_, renameCmd := u.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.Equal(t, "Parser fixes", u.session.Title)
	require.False(t, u.dialog.ContainsDialog(dialog.RecapID))
	feedRecapCmds(t, u, renameCmd)
	require.Len(t, ws.savedSessions, 1)
	require.Equal(t, "Parser fixes", ws.savedSessions[0].Title)
	require.Equal(t, "s1", ws.savedSessions[0].ID)

	// Reopen and close with Esc.
	u.textarea.SetValue("/recap")
	_, cmd = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	feedRecapCmds(t, u, cmd)
	require.True(t, u.dialog.ContainsDialog(dialog.RecapID))
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.RecapID))
}

func TestRecapDialogPaletteErrorRetry(t *testing.T) {
	u, ws := newRecapBtwUI(t, true, false)
	call := 0
	ws.recapFn = func(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error) {
		call++
		if call == 1 {
			return workspace.RecapResult{}, &sideband.RPCError{
				Code:    sideband.CodeInternalError,
				Message: "no activity",
				Data:    json.RawMessage(`{"code":"RECAP_NO_ACTIVITY"}`),
			}
		}
		if call == 2 {
			return workspace.RecapResult{}, errors.New("transient failure")
		}
		return workspace.RecapResult{Summary: "Recovered recap."}, nil
	}

	require.Nil(t, u.openCommandsDialog())
	for _, r := range "recap" {
		_, _ = u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.dialog.ContainsDialog(dialog.RecapID))
	rd := u.dialog.Dialog(dialog.RecapID).(*dialog.Recap)
	require.True(t, rd.Loading())
	require.Contains(t, dialogRenderText(t, rd), "Generating recap")
	feedRecapCmds(t, u, cmd)
	require.Len(t, ws.recapCalls, 1)
	require.True(t, ws.recapCalls[0].force)
	require.Contains(t, rd.Error(), "No activity to recap")
	require.Contains(t, dialogRenderText(t, rd), "No activity to recap")

	// Retry after a generic error keeps the dialog open with the error and
	// requests a fresh (forced) recap.
	_, retryCmd := u.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	require.True(t, rd.Loading())
	feedRecapCmds(t, u, retryCmd)
	require.Len(t, ws.recapCalls, 2)
	require.True(t, ws.recapCalls[1].force)
	require.NotEmpty(t, rd.Error())
	require.NotContains(t, rd.Error(), "No activity")

	_, retryCmd = u.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	feedRecapCmds(t, u, retryCmd)
	require.Len(t, ws.recapCalls, 3)
	require.Equal(t, "Recovered recap.", rd.Summary())
	require.Empty(t, rd.Error())
}

func dialogRenderText(t *testing.T, d dialog.Dialog) string {
	t.Helper()
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	return screenBufferText(scr)
}

func TestRecapUnavailableHostWarnsAndDoesNotSend(t *testing.T) {
	u, ws := newRecapBtwUI(t, false, false)
	ws.merged = []workspace.AgentCommand{{Name: "recap"}, {Name: "btw"}}
	ws.sideband = ws.merged

	require.Nil(t, u.openCommandsDialog())
	d := u.dialog.Dialog(dialog.CommandsID)
	require.NotNil(t, d)
	scr := uv.NewScreenBuffer(120, 40)
	d.Draw(scr, image.Rect(0, 0, 120, 40))
	rendered := screenBufferText(scr)
	require.NotContains(t, rendered, "Recap Session")
	require.NotContains(t, rendered, "Side Question…")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})

	for _, line := range []string{"/recap", "/btw what is this?"} {
		u.textarea.SetValue(line)
		_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		msgs := collectCmdMsgs(t, cmd)
		var warned bool
		for _, msg := range msgs {
			if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn {
				warned = true
			}
		}
		require.True(t, warned, "%q must warn when the host is unavailable", line)
		require.Empty(t, ws.executeCalls, "unavailable native alias must not execute an agent command")
		require.Empty(t, ws.runPrompts, "unavailable native alias must not send a prompt")
		require.Empty(t, ws.recapCalls)
		require.Empty(t, ws.btwAskCalls)
		require.False(t, u.dialog.ContainsDialog(dialog.RecapID))
		require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
		require.Empty(t, u.textarea.Value())
	}
}

func TestAutoRecapCacheDismissAndSessionSwitch(t *testing.T) {
	u, ws := newRecapBtwUI(t, true, false)
	ws.recapFn = func(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error) {
		if len(ws.recapCalls) > 1 {
			return workspace.RecapResult{Summary: "Second recap."}, nil
		}
		return workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"}, nil
	}
	msgs := recapMessages("s1")

	_, cmd := u.Update(loadSessionMsg{session: sessionForTest("s1"), messages: msgs})
	require.NotNil(t, cmd)
	require.Empty(t, ws.recapCalls, "auto recap must run off Update")
	var recapMsgs []recapGenerateMsg
	for _, msg := range collectCmdMsgs(t, cmd) {
		if rm, ok := msg.(recapGenerateMsg); ok {
			recapMsgs = append(recapMsgs, rm)
		}
	}
	require.Len(t, recapMsgs, 1)
	require.True(t, recapMsgs[0].auto)
	_, _ = u.Update(recapMsgs[0])
	require.Len(t, ws.recapCalls, 1)
	require.False(t, ws.recapCalls[0].force)
	require.True(t, u.autoRecapActive())
	require.Equal(t, workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"}, u.autoRecap.result)
	require.False(t, u.layout.recap.Empty(), "the auto recap row reserves chrome space")

	chatLen := u.chat.Len()
	view := u.View()
	require.Contains(t, view.Content, "Recap: We fixed the parser.")
	require.Equal(t, chatLen, u.chat.Len(), "auto recap must not be added to the transcript")
	require.Equal(t, u.layout.recap, u.recapRowArea)
	require.False(t, u.recapDismissArea.Empty())
	require.Equal(t, u.layout.recap.Min.Y, u.layout.main.Max.Y, "recap sits directly below the transcript")
	require.LessOrEqual(t, u.layout.recap.Max.Y, u.layout.editor.Min.Y)

	// Reusing the same activity key does not issue another call.
	require.Nil(t, u.maybeAutoRecap("s1", msgs))
	require.Len(t, ws.recapCalls, 1)
	require.True(t, u.autoRecapActive())

	// Switching sessions hides the old row, and switching back reuses the
	// cached result without another call.
	_, _ = u.Update(loadSessionMsg{session: sessionForTest("s2"), messages: nil})
	require.False(t, u.autoRecapActive())
	u.View()
	require.NotContains(t, u.View().Content, "Recap: We fixed")

	_, cmd = u.Update(loadSessionMsg{session: sessionForTest("s1"), messages: msgs})
	require.Nil(t, cmd, "unchanged session uses the per-session cache")
	require.True(t, u.autoRecapActive())
	require.Len(t, ws.recapCalls, 1)

	// Clicking the dismiss × hides the row and remembers the dismissal for
	// the same activity key.
	u.View()
	require.False(t, u.recapDismissArea.Empty())
	point := u.recapDismissArea.Min
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.False(t, u.autoRecapActive())
	u.View()
	require.NotContains(t, u.View().Content, "Recap: We fixed")
	require.Nil(t, u.maybeAutoRecap("s1", msgs))
	require.False(t, u.autoRecapActive())
	require.Len(t, ws.recapCalls, 1)

	// New activity invalidates the dismissal and requests a fresh recap.
	more := append(append([]message.Message(nil), msgs...),
		message.Message{ID: "u3", Role: message.User, SessionID: "s1", Parts: []message.ContentPart{message.TextContent{Text: "third"}}},
		message.Message{ID: "a3", Role: message.Assistant, SessionID: "s1", Parts: []message.ContentPart{message.TextContent{Text: "third answer"}}},
	)
	cmd = u.maybeAutoRecap("s1", more)
	require.NotNil(t, cmd)
	for _, msg := range collectCmdMsgs(t, cmd) {
		if rm, ok := msg.(recapGenerateMsg); ok {
			_, _ = u.Update(rm)
		}
	}
	require.Len(t, ws.recapCalls, 2)
	require.True(t, u.autoRecapActive())
	require.Equal(t, "Second recap.", u.autoRecap.result.Summary)
	require.Contains(t, u.View().Content, "Recap: Second recap.")

	// The next user message hides the auto row without adding it to history.
	userMsg := message.Message{ID: "u4", Role: message.User, SessionID: "s1", Parts: []message.ContentPart{message.TextContent{Text: "next"}}}
	_, _ = u.Update(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: userMsg})
	require.False(t, u.autoRecapActive())
	u.View()
	require.NotContains(t, u.View().Content, "Recap: Second recap.")
}

func TestAutoRecapClickOpensPanelAndNarrowLayout(t *testing.T) {
	u, ws := newRecapBtwUI(t, true, false)
	ws.recapFn = func(ctx context.Context, sessionID string, force bool) (workspace.RecapResult, error) {
		return workspace.RecapResult{Summary: "We fixed the parser.", Title: "Parser fixes"}, nil
	}
	msgs := recapMessages("s1")
	cmd := u.maybeAutoRecap("s1", msgs)
	require.NotNil(t, cmd)
	for _, msg := range collectCmdMsgs(t, cmd) {
		if rm, ok := msg.(recapGenerateMsg); ok {
			_, _ = u.Update(rm)
		}
	}
	require.True(t, u.autoRecapActive())
	u.mouseHover = true
	u.View()
	require.False(t, u.recapRowArea.Empty())
	// Hovering the row highlights it without changing geometry.
	pt := image.Pt(u.recapRowArea.Min.X+3, u.recapRowArea.Min.Y+1)
	_, _ = u.Update(tea.MouseMotionMsg(tea.Mouse{X: pt.X, Y: pt.Y}))
	require.True(t, u.autoRecapHovered)
	require.Equal(t, u.layout.recap, u.recapRowArea)
	// Clicking the row expands the full panel without another request.
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{X: pt.X, Y: pt.Y, Button: tea.MouseLeft}))
	require.True(t, u.dialog.ContainsDialog(dialog.RecapID))
	rd := u.dialog.Dialog(dialog.RecapID).(*dialog.Recap)
	require.False(t, rd.Loading())
	require.Equal(t, "We fixed the parser.", rd.Summary())
	require.Len(t, ws.recapCalls, 1, "expanding the row must not re-request a recap")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.RecapID))

	// Narrow terminals draw without overflowing and keep the row geometry
	// inside the box.
	u.width, u.height = 28, 24
	u.updateLayoutAndSize()
	u.View()
	require.False(t, u.recapRowArea.Empty())
	require.True(t, u.recapDismissArea.In(u.recapRowArea))
	require.LessOrEqual(t, u.recapRowArea.Dx(), u.width)
	for _, line := range strings.Split(u.View().Content, "\n") {
		require.LessOrEqual(t, ansi.StringWidth(strings.TrimRight(ansi.Strip(line), " ")), u.width)
	}

	u.width, u.height = 10, 20
	u.updateLayoutAndSize()
	u.View()
	require.True(t, u.layout.recap.Empty(), "too narrow to show the recap chrome row")
}

func TestAutoRecapOptOutAndStaleDiscard(t *testing.T) {
	u, ws := newRecapBtwUI(t, true, false)
	ws.cfg = &config.Config{Options: &config.Options{TUI: &config.TUIOptions{RecapOnOpen: boolPtr(false)}}}
	msgs := recapMessages("s1")
	_, cmd := u.Update(loadSessionMsg{session: sessionForTest("s1"), messages: msgs})
	for _, msg := range collectCmdMsgs(t, cmd) {
		_, isRecap := msg.(recapGenerateMsg)
		require.False(t, isRecap, "config opt-out skips the auto recap request")
	}
	require.Empty(t, ws.recapCalls)
	require.False(t, u.autoRecapActive())
	require.Nil(t, u.maybeAutoRecap("s1", msgs))
	u.View()
	require.NotContains(t, u.View().Content, "Recap:")

	// Stale auto result after a session switch is discarded.
	u2, ws2 := newRecapBtwUI(t, true, false)
	cmd = u2.maybeAutoRecap("s1", recapMessages("s1"))
	require.NotNil(t, cmd)
	var stale recapGenerateMsg
	for _, msg := range collectCmdMsgs(t, cmd) {
		if rm, ok := msg.(recapGenerateMsg); ok {
			stale = rm
		}
	}
	_, _ = u2.Update(loadSessionMsg{session: sessionForTest("s2"), messages: nil})
	_, _ = u2.Update(stale)
	require.False(t, u2.autoRecapActive())
	require.Len(t, ws2.recapCalls, 1, "the in-flight request ran, but its result was discarded after switch")
	require.Empty(t, u2.recapCache, "stale result must not populate the new session's cache")

	// Auto recap is skipped for empty or single-message sessions.
	u3, ws3 := newRecapBtwUI(t, true, false)
	require.Nil(t, u3.maybeAutoRecap("s1", nil))
	require.Nil(t, u3.maybeAutoRecap("s1", []message.Message{
		{ID: "u1", Role: message.User, SessionID: "s1", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}},
	}))
	require.Empty(t, ws3.recapCalls)
}
