package dialog

import (
	"image"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/charmbracelet/crush/internal/workspace"
)

func typeBtwRunes(d *SideQuestion, s string) {
	for _, r := range s {
		d.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestSideQuestionDialogAskAnswerAndActions(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewSideQuestion(com, "s1", nil)
	require.Equal(t, SideQuestionID, d.ID())
	require.Equal(t, "s1", d.SessionID())
	rendered := dialogText(d)
	require.Contains(t, rendered, "Side Question")
	require.Contains(t, rendered, "does not interrupt the main task")

	// Typing a normal question, including action letters, edits the input.
	typeBtwRunes(d, "What changed?")
	require.Equal(t, "What changed?", d.InputValue())
	require.Empty(t, d.Turns())

	action := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	ask, ok := action.(ActionSideQuestionAsk)
	require.True(t, ok, "enter must ask, got %T", action)
	require.Equal(t, "s1", ask.SessionID)
	require.Equal(t, "What changed?", ask.Question)
	require.Empty(t, ask.History)
	require.True(t, d.Loading())
	require.Equal(t, "What changed?", d.PendingQuestion())
	require.Empty(t, d.InputValue())
	require.Contains(t, dialogText(d), "does not interrupt the main task")
	require.Contains(t, dialogText(d), "Asking")

	// While loading, escape/ctrl+c cancel instead of closing.
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionSideQuestionCancel)
	require.True(t, ok)
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}).(ActionSideQuestionCancel)
	require.True(t, ok)
	// Typing is ignored while loading.
	typeBtwRunes(d, "ignored")
	require.Empty(t, d.InputValue())

	d.SetAnswer("ignored", "The parser changed.")
	require.False(t, d.Loading())
	require.Len(t, d.Turns(), 1)
	require.Equal(t, workspace.SideQuestionTurn{Question: "What changed?", Answer: "The parser changed."}, d.Turns()[0])
	require.Equal(t, "The parser changed.", d.LatestAnswer())
	rendered = dialogText(d)
	require.Contains(t, rendered, "What changed?")
	require.Contains(t, rendered, "The parser changed.")

	// With an empty input, single-letter shortcuts act on the latest answer.
	insert, ok := d.HandleMsg(tea.KeyPressMsg{Code: 's', Text: "s"}).(ActionSideQuestionInsert)
	require.True(t, ok)
	require.Equal(t, "The parser changed.", insert.Text)
	copied, ok := d.HandleMsg(tea.KeyPressMsg{Code: 'c', Text: "c"}).(ActionSideQuestionCopy)
	require.True(t, ok)
	require.Equal(t, "The parser changed.", copied.Text)
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: 'n', Text: "n"}).(ActionSideQuestionReset)
	require.True(t, ok)
	require.Empty(t, d.Turns())
	require.Contains(t, dialogText(d), "does not interrupt the main task")

	// Escape closes when idle.
	_, ok = d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape}).(ActionClose)
	require.True(t, ok)
}

func TestSideQuestionDialogActionLettersTypeWhenNoAnswer(t *testing.T) {
	t.Parallel()

	d := NewSideQuestion(newHoverCommon(), "s1", nil)
	typeBtwRunes(d, "second question")
	require.Equal(t, "second question", d.InputValue(),
		"single-letter shortcuts must not swallow question text before an answer exists")
	d.SetAnswer("second question", "first answer")
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Contains(t, dialogText(d), "second question")
}

func TestSideQuestionDialogFollowupHistoryAndError(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewSideQuestion(com, "s1", []workspace.SideQuestionTurn{
		{Question: "q1", Answer: "a1"},
		{Question: "q2", Answer: "a2"},
	})
	d.HandleMsg(tea.KeyPressMsg{Code: 'h', Text: "h"})
	d.HandleMsg(tea.KeyPressMsg{Code: 'i', Text: "i"})
	ask, ok := d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}).(ActionSideQuestionAsk)
	require.True(t, ok)
	require.Equal(t, "hi", ask.Question)
	require.Equal(t, []workspace.SideQuestionTurn{
		{Question: "q1", Answer: "a1"},
		{Question: "q2", Answer: "a2"},
	}, ask.History)

	d.SetError("boom")
	require.False(t, d.Loading())
	require.Equal(t, "boom", d.Error())
	require.Equal(t, "hi", d.InputValue(), "failed question is restored for retry")
	require.Len(t, d.Turns(), 2)
	require.Contains(t, dialogText(d), "boom")

	// A single-letter shortcut does not fire while the input has a draft.
	d.HandleMsg(tea.KeyPressMsg{Code: 'a', Text: "a"})
	action := d.HandleMsg(tea.KeyPressMsg{Code: 's', Text: "s"})
	_, isInsert := action.(ActionSideQuestionInsert)
	require.False(t, isInsert, "typing s in a non-empty input must edit the draft")
	require.Contains(t, d.InputValue(), "s")

	// Empty input then s triggers insert.
	action = d.HandleMsg(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	_, isInsert = action.(ActionSideQuestionInsert)
	require.True(t, isInsert, "ctrl+s inserts even with a draft")
}

func TestSideQuestionHistoryBudget(t *testing.T) {
	t.Parallel()

	require.Nil(t, SideQuestionHistory(nil))
	many := []workspace.SideQuestionTurn{
		{Question: "q1", Answer: "a1"},
		{Question: "q2", Answer: "a2"},
		{Question: "q3", Answer: "a3"},
		{Question: "q4", Answer: "a4"},
		{Question: "q5", Answer: "a5"},
	}
	history := SideQuestionHistory(many)
	require.Equal(t, []workspace.SideQuestionTurn{
		{Question: "q2", Answer: "a2"},
		{Question: "q3", Answer: "a3"},
		{Question: "q4", Answer: "a4"},
		{Question: "q5", Answer: "a5"},
	}, history)

	long := []workspace.SideQuestionTurn{
		{Question: "old", Answer: strings.Repeat("x", 10000)},
		{Question: "mid", Answer: strings.Repeat("y", 10000)},
		{Question: "new", Answer: strings.Repeat("z", 10000)},
	}
	history = SideQuestionHistory(long)
	require.Len(t, history, 2, "oldest pair is dropped to fit the character budget")
	require.Equal(t, "mid", history[0].Question)
	require.Equal(t, "new", history[1].Question)
	total := 0
	for _, turn := range history {
		total += utf8.RuneCountInString(turn.Question) + utf8.RuneCountInString(turn.Answer)
	}
	require.LessOrEqual(t, total, sideQuestionHistoryCharBudget)

	huge := []workspace.SideQuestionTurn{{Question: "big", Answer: strings.Repeat("z", 30000)}}
	history = SideQuestionHistory(huge)
	require.Len(t, history, 1)
	require.LessOrEqual(t, utf8.RuneCountInString(history[0].Question)+utf8.RuneCountInString(history[0].Answer), sideQuestionHistoryCharBudget)
}

func TestSideQuestionDialogMouseButtonsAndNarrowWidth(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewSideQuestion(com, "s1", []workspace.SideQuestionTurn{{Question: "Q", Answer: "A"}})
	drawHoverDialog(d)

	x, y := btwButtonPoint(t, d, 0)
	insert, ok := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionInsert)
	require.True(t, ok)
	require.Equal(t, "A", insert.Text)

	x, y = btwButtonPoint(t, d, 1)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionCopy)
	require.True(t, ok)

	x, y = btwButtonPoint(t, d, 2)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionReset)
	require.True(t, ok)
	require.Empty(t, d.Turns())

	drawHoverDialog(d)
	x, y = btwButtonPoint(t, d, 1)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionClose)
	require.True(t, ok)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})).(ActionClose)
	require.True(t, ok)

	// Loading buttons expose Cancel and Close.
	d.SetPending("Pending question")
	drawHoverDialog(d)
	x, y = btwButtonPoint(t, d, 0)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionSideQuestionCancel)
	require.True(t, ok)
	x, y = btwButtonPoint(t, d, 1)
	_, ok = d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft})).(ActionClose)
	require.True(t, ok)
	d.CancelPending()
	require.False(t, d.Loading())
	require.Equal(t, "Pending question", d.InputValue())

	for _, size := range []image.Point{{24, 10}, {12, 5}} {
		scr := uv.NewScreenBuffer(size.X, size.Y)
		require.NotPanics(t, func() {
			d.Draw(scr, image.Rect(0, 0, size.X, size.Y))
		})
		text := dialogScreenText(scr)
		require.NotEmpty(t, text)
	}
}

func TestSideQuestionDialogCursorAndPaste(t *testing.T) {
	t.Parallel()

	com := newHoverCommon()
	d := NewSideQuestion(com, "s1", nil)
	scr := uv.NewScreenBuffer(100, 40)
	cur := d.Draw(scr, image.Rect(0, 0, 100, 40))
	require.NotNil(t, cur, "the input shows a cursor when idle")
	d.HandleMsg(tea.PasteMsg{Content: "pasted question"})
	require.Equal(t, "pasted question", d.InputValue())
	d.SetPending("pasted question")
	cur = d.Draw(scr, image.Rect(0, 0, 100, 40))
	require.Nil(t, cur, "the locked loading state hides the input cursor")
	d.HandleMsg(tea.PasteMsg{Content: "ignored"})
	require.Empty(t, d.InputValue())
}
