package model

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/dialog"
	"github.com/charmbracelet/crush/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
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
	require.Len(t, u.pillRects, 1, "the todo pill must publish its painted rect")
	require.Equal(t, pillSectionTodos, u.pillRects[0].section)
	require.Contains(t, chromeContentLine(u.View().Content, u.pillsRowArea.Min.Y+1), "To-Do")
	rowBefore := u.pillsRowArea
	viewBefore := u.View().Content

	hoverPoint := chromeTestPoint(u.pillRects[0].rect, 1, 1)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: hoverPoint.X, Y: hoverPoint.Y}))
	require.Equal(t, "pills", u.router().Hovered())
	require.True(t, u.pillsHovered, "motion over the pill row must set its hover affordance")
	require.Equal(t, int(pillSectionTodos)+1, u.pillsHoverPill, "motion over a pill must mark it hovered")
	require.Equal(t, rowBefore, u.pillsRowArea, "hover must not move the pill row")
	require.Equal(t, ansi.Strip(viewBefore), ansi.Strip(u.View().Content),
		"hover must highlight the pill without shifting layout")
	require.NotEqual(t, viewBefore, u.View().Content, "hover must repaint the hovered pill")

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

func TestPillsHoverTracksEachPillAndClickTogglesSection(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.session = &session.Session{ID: "s1", Title: "Pills sections"}
	u.session.Todos = []session.Todo{{
		Content:    "working",
		Status:     session.TodoStatusInProgress,
		ActiveForm: "working",
	}}
	u.promptQueue.SetFetched([]string{"queued prompt", "another prompt"})
	u.updateLayoutAndSize()
	u.View()

	require.Len(t, u.pillRects, 2, "todo and queue pills must publish their own rects")
	var todoRect, queueRect image.Rectangle
	for _, hit := range u.pillRects {
		switch hit.section {
		case pillSectionTodos:
			todoRect = hit.rect
		case pillSectionQueue:
			queueRect = hit.rect
		}
	}
	require.False(t, todoRect.Empty())
	require.False(t, queueRect.Empty())
	require.True(t, todoRect.Max.X <= queueRect.Min.X, "pill rects must not overlap")

	queuePoint := chromeTestPoint(queueRect, 1, 1)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: queuePoint.X, Y: queuePoint.Y}))
	require.Equal(t, int(pillSectionQueue)+1, u.pillsHoverPill, "only the queue pill is hovered")
	require.Equal(t, "pills", u.router().Hovered())

	// Clicking the collapsed queue pill expands the queue section.
	u.Update(tea.MouseClickMsg(tea.Mouse{X: queuePoint.X, Y: queuePoint.Y, Button: tea.MouseLeft}))
	require.True(t, u.pillsExpanded)
	require.Equal(t, pillSectionQueue, u.focusedPillSection,
		"clicking a collapsed pill must expand its own section")

	// The row moved after expansion; redraw before clicking the todo pill.
	u.View()
	var todoAfter image.Rectangle
	for _, hit := range u.pillRects {
		if hit.section == pillSectionTodos {
			todoAfter = hit.rect
		}
	}
	require.False(t, todoAfter.Empty())
	todoPoint := chromeTestPoint(todoAfter, 1, 1)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: todoPoint.X, Y: todoPoint.Y, Button: tea.MouseLeft}))
	require.True(t, u.pillsExpanded, "clicking another section must keep the panel open")
	require.Equal(t, pillSectionTodos, u.focusedPillSection,
		"clicking another pill must switch the expanded section")

	// Clicking the open section again collapses the panel.
	u.View()
	for _, hit := range u.pillRects {
		if hit.section == pillSectionTodos {
			clickPoint := chromeTestPoint(hit.rect, 1, 1)
			u.Update(tea.MouseClickMsg(tea.Mouse{X: clickPoint.X, Y: clickPoint.Y, Button: tea.MouseLeft}))
		}
	}
	require.False(t, u.pillsExpanded, "clicking the expanded pill must collapse the panel")
}

func TestHeaderHintHoverShowsFeedbackWithoutLayoutShift(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.width, u.height = 100, 30
	u.mouseHover = true
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "s1", Title: "Compact header hover"}
	u.updateLayoutAndSize()
	u.View()

	require.True(t, u.isCompact)
	hint := u.header.detailsHintArea
	require.False(t, hint.Empty())
	before := u.View().Content
	lineBefore := chromeContentLine(before, hint.Min.Y)
	point := chromeTestPoint(hint, hint.Dx()/2, 0)

	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.Equal(t, "header-hint", u.router().Hovered())
	require.True(t, u.headerHintHovered, "motion over the ctrl+d hint must set its hover affordance")
	require.Equal(t, hint, u.header.detailsHintArea, "hover must not move the hint rect")
	after := u.View().Content
	require.Equal(t, ansi.Strip(before), ansi.Strip(after), "hover must not shift the header layout")
	require.NotEqual(t, lineBefore, chromeContentLine(after, hint.Min.Y), "hover must repaint the hint")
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

// findHelpSegment returns the painted short-help segment with action, or -1.
func findHelpSegment(st *Status, action helpHintAction) int {
	for i, seg := range st.helpSegments {
		if seg.action == action {
			return i
		}
	}
	return -1
}

func TestStatusHelpClickOpensHelpDialog(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	// Wide enough that the trailing ctrl+g help hint is not truncated.
	u.width, u.height = 240, 45
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	u.View()

	area := u.status.HelpArea()
	require.False(t, area.Empty(), "the help hints must publish a pointer target")
	require.False(t, u.status.ShowingAll())
	idx := findHelpSegment(u.status, helpHintOpenHelp)
	require.GreaterOrEqual(t, idx, 0, "the ctrl+g help hint must be actionable and visible")
	seg := u.status.helpSegments[idx]
	point := image.Pt((seg.start+seg.end)/2, area.Min.Y)

	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.dialog.ContainsDialog(dialog.HelpID), "clicking the help hint must open the help dialog")
	require.False(t, u.status.ShowingAll(), "the status bar must keep its short help")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.dialog.ContainsDialog(dialog.HelpID), "escape must close the help dialog")
	require.False(t, u.status.ShowingAll(), "the status bar must stay in short-help mode")
}

func TestStatusDetailsHintClickTogglesDetails(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	// Wide enough for every hint and short enough to stay in compact mode.
	u.width, u.height = 360, 25
	u.header = newHeader(u.com)
	u.session = &session.Session{ID: "s1", Title: "Status details hint"}
	u.updateLayoutAndSize()
	u.View()

	require.True(t, u.isCompact)
	idx := findHelpSegment(u.status, helpHintToggleDetails)
	require.GreaterOrEqual(t, idx, 0,
		"compact short help must include the actionable ctrl+d details hint; line=%q",
		chromeContentLine(u.View().Content, u.status.HelpArea().Min.Y))
	seg := u.status.helpSegments[idx]
	require.Contains(t, chromeContentLine(u.View().Content, u.status.HelpArea().Min.Y), "ctrl+d")

	// Every visible hint carries its binding and a click on another hint
	// runs that hint's action without opening details or toggling help.
	for _, other := range u.status.helpSegments {
		require.True(t, other.binding.Enabled(), "every short-help segment must carry an enabled binding")
		if other.binding.Help().Desc != "copy" {
			continue
		}
		point := image.Pt((other.start+other.end)/2, u.status.HelpArea().Min.Y)
		got, ok := u.status.HelpBindingAt(point.X, point.Y)
		require.True(t, ok)
		require.Equal(t, other.binding.Help(), got.Help())
		u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
		require.False(t, u.detailsOpen, "another hint must not open details")
		require.False(t, u.status.ShowingAll(), "another hint must not toggle help")
		break
	}

	point := image.Pt((seg.start+seg.end)/2, u.status.HelpArea().Min.Y)
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.True(t, u.detailsOpen, "clicking the ctrl+d status hint must open details")
	require.False(t, u.status.ShowingAll(), "the details hint must not toggle help")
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

func TestDetailsOverlayInsideClickIsConsumed(t *testing.T) {
	t.Parallel()

	u := newCompactDetailsUI(t)
	require.False(t, u.detailsPanelArea.Empty())

	selected := u.chat.Selected()
	focus := u.focus
	editorValue := u.textarea.Value()
	inside := chromeTestPoint(u.detailsPanelArea, 2, 1)
	require.True(t, image.Pt(inside.X, inside.Y).In(u.detailsPanelArea))
	for _, row := range u.detailsFileRects {
		require.False(t, image.Pt(inside.X, inside.Y).In(row), "test point must not be a file row")
	}

	u.Update(tea.MouseClickMsg(tea.Mouse{X: inside.X, Y: inside.Y, Button: tea.MouseLeft}))
	require.True(t, u.detailsOpen, "a click inside the panel must be consumed, not close it")
	require.False(t, u.chat.HasHighlight(), "the overlay must stop chat text selection")
	require.Equal(t, selected, u.chat.Selected(), "the overlay must stop chat item selection")
	require.Equal(t, focus, u.focus, "the overlay must stop focus changes")
	require.Equal(t, editorValue, u.textarea.Value(), "the overlay must stop editor clicks")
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
