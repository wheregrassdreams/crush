package model

import (
	"context"
	"fmt"
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/workspace"
)

// newBtwDockUI builds a wide, non-compact chat UI with the fake BTW host so
// the dock presentation is available.
func newBtwDockUI(t *testing.T) (*UI, *recapBtwWorkspace) {
	t.Helper()
	u, ws := newRecapBtwUI(t, false, true)
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return fmt.Sprintf("answer to %s", question), nil
	}
	u.width, u.height = 140, 45
	u.updateLayoutAndSize()
	require.False(t, u.isCompact)
	return u, ws
}

func openBtwDock(t *testing.T, u *UI) *dialog.SideQuestion {
	t.Helper()
	u.textarea.SetValue("/btw")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.btwDock, "wide terminal must open the dock")
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID), "dock must not open the overlay")
	require.NotNil(t, u.btwPanel)
	return u.btwPanel
}

func TestBtwDockWideOpenMainComposerAndChatStayUsable(t *testing.T) {
	u, ws := newBtwDockUI(t)
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "dock answer", nil
	}

	// Typed /btw <question> routes to the right dock and starts the request
	// without touching the main transcript, queue or composer.
	u.textarea.SetValue("/btw What changed?")
	_, cmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.btwDock)
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID) == false)
	d := u.btwPanel
	require.NotNil(t, d)
	require.True(t, d.Loading())
	require.Equal(t, uiFocusDock, u.focus, "opening the dock focuses its input")
	require.Empty(t, u.textarea.Value())
	require.Empty(t, ws.runPrompts)
	runSideCmds(t, u, cmd)
	require.False(t, d.Loading())
	require.Equal(t, "dock answer", d.LatestAnswer())
	require.Zero(t, u.chat.Len())
	require.Empty(t, ws.runPrompts)

	// On wide layout the dock occupies the right sidebar slot and leaves the
	// chat/composer usable. The dock mouse region is scoped and non-opaque.
	view := u.View()
	require.Contains(t, view.Content, "Side Question (BTW)")
	require.Contains(t, view.Content, "dock answer")
	reg, ok := u.router().Region("btw-dock")
	require.True(t, ok, "dock must publish its pointer region")
	require.False(t, reg.Opaque, "dock region must not be an opaque full-screen takeover")
	require.Equal(t, u.layout.sidebar, reg.Rect)
	mainPoint := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+2)
	require.False(t, mainPoint.In(reg.Rect), "dock region must not cover the chat")
	_, ok = u.router().Region("dialog")
	require.False(t, ok, "an open dock must not register the opaque dialog region")

	// Clicking the composer pulls focus out of the dock; typing and sending
	// then behave exactly like a normal main prompt.
	composer := u.composerTextareaRect()
	require.False(t, composer.Empty())
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      composer.Min.X + 1,
		Y:      composer.Min.Y,
		Button: tea.MouseLeft,
	}))
	require.Equal(t, uiFocusEditor, u.focus)
	typePanelText(t, u, "main prompt")
	require.Equal(t, "main prompt", u.textarea.Value())
	require.True(t, u.btwDockVisible(), "dock stays open beside the composer")
	require.Equal(t, "", d.InputValue(), "main typing must not touch the BTW draft")
	_, sendCmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = executeCmdMessages(sendCmd)
	require.Equal(t, []string{"main prompt"}, ws.runPrompts, "main composer still sends while the dock is open")
	require.True(t, u.btwDockVisible())

	// Seeded transcript scrolls with the wheel while the dock remains open.
	for i := range 80 {
		u.chat.AppendMessages(testMessageItem{id: fmt.Sprintf("m-%d", i), text: fmt.Sprintf("message %d", i)})
	}
	u.updateLayoutAndSize()
	u.chat.ScrollToBottom()
	before := u.chat.Offset()
	require.Greater(t, before, 0, "chat needs to be scrollable for this assertion")
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.main.Min.X + 2,
		Y:      u.layout.main.Min.Y + 1,
		Button: tea.MouseLeft,
	}))
	require.Equal(t, uiFocusMain, u.focus)
	_, _ = u.Update(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: u.layout.main.Min.X + 2, Y: u.layout.main.Min.Y + 1},
		DeltaY: -3,
	})
	require.Less(t, u.chat.Offset(), before, "wheel over the main chat scrolls chat, not the dock")
	require.True(t, u.btwDockVisible())

	// Clicking anywhere in the dock focuses it again without closing it.
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.sidebar.Min.X + 4,
		Y:      u.layout.sidebar.Min.Y + 6,
		Button: tea.MouseLeft,
	}))
	require.Equal(t, uiFocusDock, u.focus)
	require.True(t, u.btwDockVisible())
}

func TestBtwDockFocusKeysEscLadderAndTabCycle(t *testing.T) {
	u, ws := newBtwDockUI(t)
	openBtwDock(t, u)
	d := u.btwPanel
	require.Equal(t, uiFocusDock, u.focus)

	// Tab cycles composer -> chat -> dock -> composer.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, uiFocusEditor, u.focus)
	require.True(t, u.textarea.Focused())
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, uiFocusMain, u.focus)
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, uiFocusDock, u.focus)
	require.True(t, u.btwDockVisible())

	// Esc while idle leaves the input for the composer, keeping the dock and
	// its draft.
	typePanelText(t, u, "draft question")
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, uiFocusEditor, u.focus)
	require.True(t, u.btwDockVisible())
	require.Equal(t, "draft question", d.InputValue())

	// Refocus dock, then cancel an in-flight request with Esc (does not
	// close the dock) and confirm the question is restored for editing.
	u.focusBtwDock()
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, d.Loading())
	_, cancelCmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, d.Loading())
	require.True(t, u.btwDockVisible())
	require.Equal(t, "draft question", d.InputValue())
	require.Nil(t, u.btwInflight)
	runSideCmds(t, u, cancelCmd)
	require.Len(t, ws.btwCancelCalls, 1)

	// Ctrl+C while idle closes the dock instead of opening the quit dialog.
	u.focusBtwDock()
	_, _ = u.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.False(t, u.btwDockVisible())
	require.False(t, u.dialog.ContainsDialog(dialog.QuitID), "ctrl+c in BTW focus must not quit")
	require.Equal(t, uiFocusEditor, u.focus)

	// Explicit alt+q closes the dock too.
	openBtwDock(t, u)
	_, _ = u.Update(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.False(t, u.btwDockVisible())
	require.Nil(t, u.btwPanel)
}

func TestBtwDockActionsInsertCopyNewTopicAndPaste(t *testing.T) {
	u, ws := newBtwDockUI(t)
	d := openBtwDock(t, u)

	// Paste goes to the focused dock input, not the main composer.
	u.textarea.SetValue("keep draft")
	_, _ = u.Update(tea.PasteMsg{Content: "pasted question"})
	require.Equal(t, "pasted question", d.InputValue())
	require.Equal(t, "keep draft", u.textarea.Value())

	_, askCmd := u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.NotNil(t, askCmd)
	runSideCmds(t, u, askCmd)
	require.Equal(t, "answer to pasted question", d.LatestAnswer())

	// Insert preserves the draft, keeps the dock open, focuses the composer
	// and never auto-sends.
	u.textarea.SetValue("draft: ")
	u.textarea.MoveToEnd()
	u.focusBtwDock()
	_, insertCmd := u.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	feedRecapCmds(t, u, insertCmd)
	require.Equal(t, "draft: "+d.LatestAnswer(), u.textarea.Value())
	require.Equal(t, uiFocusEditor, u.focus)
	require.True(t, u.btwDockVisible(), "insert keeps the dock open")
	require.Empty(t, ws.runPrompts, "insert must not auto-send")

	// Copy keeps the dock open and returns a clipboard command.
	u.focusBtwDock()
	_, copyCmd := u.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	require.NotNil(t, copyCmd)
	require.True(t, u.btwDockVisible())

	// New topic clears the side thread and the per-session memory.
	u.focusBtwDock()
	_, _ = u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Empty(t, d.Turns())
	require.Empty(t, u.btwThreads["s1"])
	require.True(t, u.btwDockVisible())
	require.Zero(t, u.chat.Len(), "side question actions never become transcript messages")
}

func TestBtwDockFullscreenSceneToggleAndReturn(t *testing.T) {
	u, ws := newBtwDockUI(t)
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "long answer for reading", nil
	}
	d := openBtwDock(t, u)
	runSideCmds(t, u, submitBtwPanelQuestion(t, u, "explain"))
	require.Equal(t, "long answer for reading", d.LatestAnswer())
	chatLen := u.chat.Len()

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyF2})
	require.True(t, u.btwFullscreen)
	require.True(t, u.btwSceneVisible())
	require.Equal(t, uiFocusDock, u.focus)
	view := u.View()
	require.Contains(t, view.Content, "Side Question (BTW)")
	require.Contains(t, view.Content, "long answer for reading")
	require.Contains(t, view.Content, "full screen")
	require.False(t, u.layout.scene.Empty(), "full-screen scene must occupy the workspace")
	reg, ok := u.router().Region("btw-scene")
	require.True(t, ok)
	require.Equal(t, u.layout.scene, reg.Rect)

	// Esc returns to the dock and preserves the same state; nothing is
	// written to the transcript.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.btwFullscreen)
	require.True(t, u.btwDockVisible())
	require.Equal(t, uiFocusDock, u.focus)
	require.Equal(t, "long answer for reading", d.LatestAnswer())
	require.Equal(t, chatLen, u.chat.Len())
	require.Empty(t, ws.runPrompts)
	view = u.View()
	require.NotContains(t, view.Content, "full screen")
}

func TestBtwDockResizeSwitchesBetweenDockAndOverlayKeepingState(t *testing.T) {
	u, ws := newBtwDockUI(t)
	d := openBtwDock(t, u)

	// Start a request and type a draft follow-up (blocked while loading, so
	// set draft before asking instead). State examined across the resize:
	// turns, input draft and in-flight request.
	ws.btwAskFn = func(ctx context.Context, sessionID, question string, history []workspace.SideQuestionTurn, requestID string) (string, error) {
		return "resized answer", nil
	}
	runSideCmds(t, u, submitBtwPanelQuestion(t, u, "first"))
	require.Equal(t, "resized answer", d.LatestAnswer())
	typePanelText(t, u, "draft stays")
	require.Equal(t, d, u.btwPanel)

	// Shrink below the compact breakpoint: the same state object moves into
	// the overlay and the dock disappears.
	_, _ = u.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	require.True(t, u.isCompact)
	require.False(t, u.btwDock)
	require.False(t, u.btwDockVisible())
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID), "narrow fallback must use the overlay")
	overlay, ok := u.dialog.Dialog(dialog.SideQuestionID).(*dialog.SideQuestion)
	require.True(t, ok)
	require.Same(t, d, overlay, "dock and overlay must share one state object")
	require.Equal(t, "resized answer", overlay.LatestAnswer())
	require.Equal(t, "draft stays", overlay.InputValue())
	require.Equal(t, uiFocusEditor, u.focus)
	require.False(t, u.btwPanel.Loading())

	// An in-flight request started while narrow survives widening back to
	// the dock.
	u.textarea.SetValue("")
	cmd := submitBtwPanelQuestion(t, u, "second")
	require.True(t, u.btwPanel.Loading())
	_, _ = u.Update(tea.WindowSizeMsg{Width: 140, Height: 45})
	require.False(t, u.isCompact)
	require.True(t, u.btwDock)
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.Same(t, d, u.btwPanel)
	require.True(t, d.Loading(), "in-flight loading state must survive the transition")
	require.Equal(t, uiFocusDock, u.focus)
	runSideCmds(t, u, cmd)
	require.False(t, d.Loading())
	require.Len(t, d.Turns(), 2)
	require.Equal(t, "resized answer", d.LatestAnswer())

	// Shrinking while the full-screen scene is open falls back to the
	// overlay and clears the scene flag.
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyF2})
	require.True(t, u.btwFullscreen)
	_, _ = u.Update(tea.WindowSizeMsg{Width: 90, Height: 28})
	require.False(t, u.btwFullscreen)
	require.False(t, u.btwDock)
	require.True(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
}

func TestBtwDockPaletteAndNarrowFallbackRouting(t *testing.T) {
	// Wide palette entry opens the dock.
	u, ws := newBtwDockUI(t)
	require.Nil(t, u.openCommandsDialog())
	for _, r := range "btw" {
		_, _ = u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.btwDock)
	require.False(t, u.dialog.ContainsDialog(dialog.SideQuestionID))
	require.False(t, u.dialog.ContainsDialog(dialog.CommandsID))
	require.Empty(t, ws.btwAskCalls)

	// Narrow terminal keeps the existing overlay fallback.
	narrow, nws := newRecapBtwUI(t, false, true)
	narrow.width, narrow.height = 100, 30
	narrow.updateLayoutAndSize()
	narrow.textarea.SetValue("/btw")
	_, _ = narrow.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, narrow.btwDock)
	require.True(t, narrow.dialog.ContainsDialog(dialog.SideQuestionID))
	require.Empty(t, nws.btwAskCalls)
}

func TestBtwDockLoadingStaleResultsCloseAndSessionSwitch(t *testing.T) {
	u, ws := newBtwDockUI(t)
	_ = openBtwDock(t, u)

	// Close (alt+q) while a request is in flight cancels it and discards the
	// late result.
	cmd := submitBtwPanelQuestion(t, u, "close while waiting")
	require.NotNil(t, cmd)
	requestID := u.btwInflight.requestID
	_, closeCmd := u.Update(tea.KeyPressMsg{Code: 'q', Mod: tea.ModAlt})
	require.False(t, u.btwDockVisible())
	require.Nil(t, u.btwInflight)
	runSideCmds(t, u, closeCmd)
	require.NotEmpty(t, ws.btwCancelCalls)
	last := ws.btwCancelCalls[len(ws.btwCancelCalls)-1]
	require.Equal(t, "s1", last.sessionID)
	require.Equal(t, requestID, last.requestID)
	_, _ = u.Update(sideQuestionResultMsg{
		sessionID: "s1",
		requestID: requestID,
		question:  "close while waiting",
		answer:    "late",
	})
	require.Empty(t, u.btwThreads["s1"])
	require.False(t, u.btwDockVisible())

	// Session switch closes the dock, cancels the in-flight request and
	// discards its stale result.
	openBtwDock(t, u)
	cmd = submitBtwPanelQuestion(t, u, "session switch")
	requestID = u.btwInflight.requestID
	_, switchCmd := u.Update(loadSessionMsg{session: sessionForTest("s2"), messages: nil})
	require.False(t, u.btwDockVisible())
	require.Nil(t, u.btwPanel)
	require.Equal(t, uiFocusEditor, u.focus)
	require.Nil(t, u.btwInflight)
	runSideCmds(t, u, switchCmd)
	require.NotEmpty(t, ws.btwCancelCalls)
	last = ws.btwCancelCalls[len(ws.btwCancelCalls)-1]
	require.Equal(t, "s1", last.sessionID)
	require.Equal(t, requestID, last.requestID)
	_, _ = u.Update(sideQuestionResultMsg{
		sessionID: "s1",
		requestID: requestID,
		question:  "session switch",
		answer:    "stale",
	})
	require.Empty(t, u.btwThreads["s1"])
	require.Nil(t, u.btwPanel)

	// The same window size keeps the next session's dock usable.
	u.session = sessionForTest("s2")
	u.updateLayoutAndSize()
	_ = openBtwDock(t, u)
	require.Equal(t, "s2", u.btwPanel.SessionID())
}

func TestBtwDockHelpHintsAndSearchableHelp(t *testing.T) {
	u, _ := newBtwDockUI(t)
	openBtwDock(t, u)
	u.View()

	binds := u.ShortHelp()
	descs := helpDescs(binds)
	require.Contains(t, descs, "expand")
	require.Contains(t, descs, "close")
	require.Contains(t, descs, "focus editor")
	require.Contains(t, descs, "quit")

	full := u.FullHelp()
	flattened := make([]string, 0)
	for _, row := range full {
		flattened = append(flattened, helpDescs(row)...)
	}
	require.Contains(t, flattened, "composer")
	require.Contains(t, flattened, "ask")

	groups := u.helpGroups()
	found := false
	for _, g := range groups {
		if strings.Contains(g.Title, "BTW") {
			found = true
			require.NotEmpty(t, g.Entries)
		}
	}
	require.True(t, found, "searchable help must include the BTW dock group")

	// Clicking the status help "close" hint runs the same close action.
	seg := helpActionSegment(t, u, "close")
	clickHelpAction(t, u, seg)
	require.False(t, u.btwDockVisible())
}
