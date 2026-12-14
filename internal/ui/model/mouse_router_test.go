package model

import (
	"image"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/completions"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
)

// routerTestInline is a minimal inline editor that records the mouse
// interactions the UI routes to it.
type routerTestInline struct {
	wheeled float64
	clicks  int
}

func (*routerTestInline) HandleKey(tea.KeyPressMsg) (bool, tea.Cmd) { return false, nil }
func (*routerTestInline) ShortHelp() []key.Binding                  { return nil }
func (*routerTestInline) Height(int) int                            { return 3 }
func (*routerTestInline) Draw(uv.Screen, uv.Rectangle) *tea.Cursor  { return nil }
func (*routerTestInline) HeightChanged() bool                       { return false }
func (*routerTestInline) SetFocused(bool)                           {}
func (i *routerTestInline) HandleWheel(_, deltaY float64)           { i.wheeled += deltaY }
func (i *routerTestInline) HandleMouseClick(_, _ int) (bool, bool)  { i.clicks++; return false, false }
func (i *routerTestInline) SetHover(_, _ int)                       {}

var (
	_ dialog.InlineEditor         = (*routerTestInline)(nil)
	_ common.WheelScrollable      = (*routerTestInline)(nil)
	_ dialog.MouseClickableEditor = (*routerTestInline)(nil)
)

// routerRecordingDialog records the messages delivered to the front dialog.
type routerRecordingDialog struct {
	msgs []tea.Msg
}

func (*routerRecordingDialog) ID() string { return "router-recording" }
func (d *routerRecordingDialog) HandleMsg(msg tea.Msg) dialog.Action {
	d.msgs = append(d.msgs, msg)
	return nil
}
func (*routerRecordingDialog) Draw(uv.Screen, uv.Rectangle) *tea.Cursor { return nil }

var _ dialog.Dialog = (*routerRecordingDialog)(nil)

// TestWheelOverDialogDoesNotScrollBehind checks that a wheel over an open
// dialog never reaches the inline editor or the chat underneath, both with
// the router frame and on the legacy fallback used before the first Draw.
func TestWheelOverDialogDoesNotScrollBehind(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		framed bool
	}{
		{name: "router frame", framed: true},
		{name: "before first draw", framed: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u := newFrameTestUI(t)
			inline := &routerTestInline{}
			u.activeInline = inline
			u.focus = uiFocusEditor
			u.updateLayoutAndSize()
			dlg := &routerRecordingDialog{}
			u.dialog.OpenDialog(dlg)
			if tc.framed {
				u.View()
			}

			idx, line := u.chat.ScrollPosition()
			point := image.Pt(u.layout.editor.Min.X+1, u.layout.editor.Min.Y+1)
			u.Update(common.CoalescedWheelMsg{
				Mouse:  tea.Mouse{X: point.X, Y: point.Y},
				DeltaY: 3,
			})

			require.Zero(t, inline.wheeled, "the inline editor behind the dialog must not scroll")
			gotIdx, gotLine := u.chat.ScrollPosition()
			require.Equal(t, idx, gotIdx, "the chat behind the dialog must not scroll")
			require.Equal(t, line, gotLine)
			require.NotEmpty(t, dlg.msgs, "the dialog must receive the wheel")
			require.IsType(t, common.CoalescedWheelMsg{}, dlg.msgs[0])
		})
	}
}

// TestRightClickDoesNotActivateInlineOrStealFocus checks that only the left
// button activates inline buttons and moves keyboard focus.
func TestRightClickDoesNotActivateInlineOrStealFocus(t *testing.T) {
	t.Parallel()

	for _, button := range []tea.MouseButton{tea.MouseRight, tea.MouseMiddle} {
		t.Run(button.String(), func(t *testing.T) {
			t.Parallel()

			u := newFrameTestUI(t)
			inline := &routerTestInline{}
			u.activeInline = inline
			u.focus = uiFocusMain
			u.updateLayoutAndSize()
			u.View()

			point := image.Pt(u.layout.editor.Min.X+1, u.layout.editor.Min.Y+1)
			u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: button}))

			require.Zero(t, inline.clicks, "right/middle click must not press an inline button")
			require.Equal(t, uiFocusMain, u.focus, "right/middle click must not steal focus")
		})
	}

	t.Run("left still activates", func(t *testing.T) {
		t.Parallel()

		u := newFrameTestUI(t)
		inline := &routerTestInline{}
		u.activeInline = inline
		u.focus = uiFocusMain
		u.updateLayoutAndSize()
		u.View()

		point := image.Pt(u.layout.editor.Min.X+1, u.layout.editor.Min.Y+1)
		u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
		require.Equal(t, 1, inline.clicks)
	})
}

// TestCompletionsHoverWithEmptyTranscript checks the @ popup requests all
// motion reporting even when there is no transcript to hover.
func TestCompletionsHoverWithEmptyTranscript(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages()
	u.chat.ScrollToBottom()
	u.updateLayoutAndSize()
	u.mouseEnabled = true
	u.mouseHover = true
	u.completions = completions.New(
		u.com.Styles.Completions.Normal,
		u.com.Styles.Completions.Focused,
		u.com.Styles.Completions.Hovered,
		u.com.Styles.Completions.Match,
	)
	u.completionsOpen = true
	u.completionsPositionStart = image.Pt(u.layout.editor.Min.X+1, u.layout.editor.Min.Y)
	u.completions.SetItems([]completions.FileCompletionValue{
		{Path: "internal/ui/model/ui.go"},
		{Path: "internal/ui/mouse/mouse.go"},
	})

	require.False(t, u.chat.HasContent(), "the transcript must be empty")
	v := u.View()
	require.Equal(t, tea.MouseModeAllMotion, v.MouseMode,
		"the popup needs motion reporting to highlight rows")
	require.False(t, u.completionsArea.Empty(), "the popup must have a screen rectangle")

	point := u.completionsArea.Min.Add(image.Pt(1, 0))
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.Equal(t, "completions", u.router().Hovered())
}

// TestClickOutsideDialogDoesNotReachBaseUI checks the modal's opaque
// full-screen region keeps clicks away from the chat and focus handling.
func TestClickOutsideDialogDoesNotReachBaseUI(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetSelected(0)
	focus := u.focus
	dlg := &routerRecordingDialog{}
	u.dialog.OpenDialog(dlg)
	u.View()

	point := image.Pt(u.layout.main.Min.X+2, u.layout.main.Min.Y+2)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))

	require.Len(t, dlg.msgs, 1, "the dialog must receive the click")
	require.IsType(t, tea.MouseClickMsg{}, dlg.msgs[0])
	require.Equal(t, 0, u.chat.Selected(), "the chat underneath must not change selection")
	require.Equal(t, focus, u.focus, "the base UI must not move focus")
}

// TestWheelOverPillStillScrollsChat checks the floating pill claims clicks
// and hover but lets the wheel through to the transcript below it.
func TestWheelOverPillStillScrollsChat(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.ScrollToTop()
	u.View()
	require.False(t, u.backToBottomArea.Empty(), "the pill must be visible")

	idx, line := u.chat.ScrollPosition()
	point := u.backToBottomArea.Min.Add(image.Pt(1, 0))
	u.Update(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: point.X, Y: point.Y},
		DeltaY: 2,
	})

	gotIdx, gotLine := u.chat.ScrollPosition()
	require.NotEqual(t, [2]int{idx, line}, [2]int{gotIdx, gotLine},
		"the wheel over the pill must still scroll the chat")
}
