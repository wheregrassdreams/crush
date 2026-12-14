package model

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/stretchr/testify/require"
)

// chromeTestPoint returns a point inside rect, offset from its top-left.
func chromeTestPoint(rect image.Rectangle, dx, dy int) image.Point {
	return image.Pt(rect.Min.X+dx, rect.Min.Y+dy)
}

// chromeContentLine returns the painted line at row y, without trailing
// spaces, so styled-row comparisons ignore the screen's right padding.
func chromeContentLine(content string, y int) string {
	lines := strings.Split(content, "\n")
	if y < 0 || y >= len(lines) {
		return ""
	}
	return strings.TrimRight(lines[y], " ")
}

func TestPillsRowClickTogglesAndHoverSetsState(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.session = &session.Session{ID: "s1", Title: "Pills pointer"}
	u.session.Todos = []session.Todo{{
		Content:    "working",
		Status:     session.TodoStatusInProgress,
		ActiveForm: "working",
	}}
	u.mouseHover = true
	u.updateLayoutAndSize()
	u.View()

	require.False(t, u.pillsRowArea.Empty(), "the pill row must publish a pointer target")
	require.Contains(t, chromeContentLine(u.View().Content, u.pillsRowArea.Min.Y+1), "ctrl+t")
	require.False(t, u.pillsExpanded)

	selected := u.chat.Selected()
	focus := u.focus
	editorValue := u.textarea.Value()
	hoverPoint := chromeTestPoint(u.pillsRowArea, 4, 1)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: hoverPoint.X, Y: hoverPoint.Y}))
	require.Equal(t, "pills", u.router().Hovered())
	require.True(t, u.pillsHovered, "motion over the pill row must set its hover affordance")

	u.Update(tea.MouseClickMsg(tea.Mouse{X: hoverPoint.X, Y: hoverPoint.Y, Button: tea.MouseLeft}))
	require.True(t, u.pillsExpanded, "clicking the pill row must expand it")
	require.Equal(t, focus, u.focus, "the pill click must not move keyboard focus")
	require.Equal(t, selected, u.chat.Selected(), "the pill click must not select a chat item")
	require.Equal(t, editorValue, u.textarea.Value(), "the pill click must not edit the composer")
	require.False(t, u.chat.HasHighlight(), "the pill click must not select chat text")

	// The expanded layout moves the row; re-draw before clicking it again.
	u.View()
	require.False(t, u.pillsRowArea.Empty())
	clickPoint := chromeTestPoint(u.pillsRowArea, 4, 1)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: clickPoint.X, Y: clickPoint.Y, Button: tea.MouseLeft}))
	require.False(t, u.pillsExpanded, "clicking the pill row again must collapse it")
}

func TestHeaderHintClickTogglesDetailsOnlyInCompact(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.width, u.height = 100, 30
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "s1", Title: "Compact header"}
	u.updateLayoutAndSize()
	u.View()

	require.True(t, u.isCompact)
	require.False(t, u.header.detailsHintArea.Empty(), "compact mode must publish the ctrl+d hint")
	hint := u.header.detailsHintArea
	require.Contains(t, chromeContentLine(u.View().Content, hint.Min.Y), "ctrl+d",
		"the hint rect must cover the painted ctrl+d text")
	point := chromeTestPoint(hint, hint.Dx()/2, 0)

	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.detailsOpen, "clicking the hint must open the details overlay")
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.False(t, u.detailsOpen, "clicking the hint again must close the details overlay")

	// Outside compact mode there is no hint and no header target.
	wide := newFrameTestUI(t)
	wide.header = newHeader(wide.com)
	wide.session = &session.Session{ID: "s1", Title: "Wide header"}
	wide.updateLayoutAndSize()
	wide.View()
	require.False(t, wide.isCompact)
	require.True(t, wide.header.detailsHintArea.Empty(), "the hint must not publish a target when absent")
	wide.Update(tea.MouseClickMsg(tea.Mouse{X: 10, Y: 0, Button: tea.MouseLeft}))
	require.False(t, wide.detailsOpen, "a click outside compact mode must not toggle details")
}

func TestStatusHelpClickTogglesFullHelp(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.View()

	area := u.status.HelpArea()
	require.False(t, area.Empty(), "the help hints must publish a pointer target")
	require.False(t, u.status.ShowingAll())

	point := chromeTestPoint(area, 1, 0)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.status.ShowingAll(), "clicking the help hints must expand the help")

	u.View()
	area = u.status.HelpArea()
	point = chromeTestPoint(area, 1, 0)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.False(t, u.status.ShowingAll(), "clicking the help hints again must collapse it")
}

func TestStatusNoticeKeepsItsOwnPointerCells(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.status.ToggleHelp()
	u.updateLayoutAndSize()
	u.status.Show(util.InfoMsg{Type: util.InfoTypeError, Msg: "something failed"})
	u.View()

	notice := u.status.NoticeArea()
	require.False(t, notice.Empty())
	point := chromeTestPoint(notice, 1, 0)

	help := u.statusHelpRegion()
	require.False(t, help.Empty(), "the help hints remain clickable below the notice row")
	require.False(t, image.Pt(point.X, point.Y).In(help),
		"the notice row must not be swallowed by the help target")

	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.status.ShowingAll(), "clicking the notice must not toggle the help")
}

// newCompactDetailsUI opens the compact details overlay with two modified
// files and draws one frame so the overlay geometry is published.
func newCompactDetailsUI(t *testing.T) *UI {
	t.Helper()

	u := newFrameTestUI(t)
	u.width, u.height = 100, 30
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "s1", Title: "Compact details"}
	u.sessionFiles = []SessionFile{
		{Path: "/tmp/a.go", Additions: 2},
		{Path: "/tmp/b.go", Deletions: 1},
	}
	u.detailsOpen = true
	u.updateLayoutAndSize()
	u.View()
	return u
}

func TestDetailsOverlayOutsideClickClosesWithoutSelectingChat(t *testing.T) {
	t.Parallel()

	u := newCompactDetailsUI(t)
	require.False(t, u.detailsPanelArea.Empty())

	selected := u.chat.Selected()
	focus := u.focus
	outside := image.Pt(u.detailsPanelArea.Min.X+2, u.detailsPanelArea.Max.Y+2)
	require.False(t, outside.In(u.detailsPanelArea), "the test point must be outside the panel")

	u.Update(tea.MouseClickMsg(tea.Mouse{X: outside.X, Y: outside.Y, Button: tea.MouseLeft}))
	require.False(t, u.detailsOpen, "a click outside the panel must close it")
	require.False(t, u.chat.HasHighlight(), "the closing click must not select chat text")
	require.Equal(t, selected, u.chat.Selected(), "the closing click must not select a chat item")
	require.Equal(t, focus, u.focus, "the closing click must not move keyboard focus")
}

func TestDetailsOverlayFileRowClickOpensFile(t *testing.T) {
	t.Parallel()

	u := newCompactDetailsUI(t)
	require.Len(t, u.detailsFileRects, 2, "each visible file row must publish a pointer target")
	content := u.View().Content
	require.Contains(t, chromeContentLine(content, u.detailsFileRects[0].Min.Y), "a.go")
	require.Contains(t, chromeContentLine(content, u.detailsFileRects[1].Min.Y), "b.go")

	point := chromeTestPoint(u.detailsFileRects[0], 1, 0)
	_, cmd := u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.NotNil(t, cmd, "clicking a file row must launch the external editor")
	require.True(t, u.detailsOpen, "opening a file must leave the overlay in place")
}

func TestDetailsOverlayHoverHighlightsRows(t *testing.T) {
	t.Parallel()

	u := newCompactDetailsUI(t)
	u.mouseHover = true
	baseline := u.View().Content

	row := u.detailsFileRects[1]
	point := chromeTestPoint(row, 2, 0)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.Equal(t, "session-details", u.router().Hovered())
	require.Equal(t, 2, u.detailsHoverFile, "hovering a file row must highlight it")

	hovered := u.View().Content
	require.NotEqual(t,
		chromeContentLine(baseline, row.Min.Y),
		chromeContentLine(hovered, row.Min.Y),
		"the hovered row must repaint",
	)

	// Motion outside the panel clears the row highlight.
	outside := image.Pt(u.detailsPanelArea.Min.X+2, u.detailsPanelArea.Max.Y+2)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: outside.X, Y: outside.Y}))
	require.Zero(t, u.detailsHoverFile, "motion off the panel must clear the row highlight")
}

func TestDetailsOverlayWheelDoesNotScrollChat(t *testing.T) {
	t.Parallel()

	u := newCompactDetailsUI(t)
	before := u.chat.Offset()
	point := chromeTestPoint(u.detailsPanelArea, 2, 2)

	u.Update(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: point.X, Y: point.Y},
		DeltaY: 5,
	})
	require.Equal(t, before, u.chat.Offset(), "the overlay must not let the wheel reach the transcript")
}
