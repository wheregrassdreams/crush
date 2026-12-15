package model

import (
	"image"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// leadingSpaces counts the spaces at the start of a stripped line.
func leadingSpaces(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// drawStatusLines draws the status bar into a screen buffer and returns the
// visible content of each row.
func drawStatusLines(t *testing.T, st *Status, w, h int) []string {
	t.Helper()
	scr := uv.NewScreenBuffer(w, h)
	st.Draw(scr, uv.Rect(0, 0, w, h))
	lines := strings.Split(ansi.Strip(scr.Render()), "\n")
	return lines
}

func TestStatusDrawExpandedHelpRowsAlignWithBadge(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u
	st.SetWidth(100)
	st.ToggleHelp()
	st.SetMode(uiInputModePlan, permission.PermissionModeNormal)

	lines := drawStatusLines(t, st, 100, 6)
	require.True(t, strings.HasPrefix(lines[0], strings.Repeat(" ", badgeLeftInset)+" "+"PLAN MODE"),
		"the badge row must start with the badge inset and its padding: %q", lines[0])

	// Every subsequent help row must start at the same column as the hints
	// on the badge row: badge inset + badge width + separator + help padding.
	badge := st.modeBadge()
	wantHintsCol := badgeLeftInset + lipgloss.Width(badge) + 1 + u.com.Styles.Status.Help.GetPaddingLeft()
	for i, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			break
		}
		require.Equal(t, wantHintsCol, leadingSpaces(line),
			"expanded help row %d must align with the badge row hints", i+1)
	}
}

func TestStatusDrawExpandedHelpRowsAlignWithoutBadge(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u
	st.SetWidth(100)
	st.ToggleHelp()
	st.SetMode(uiInputModeCode, permission.PermissionModeNormal)

	lines := drawStatusLines(t, st, 100, 6)
	wantCol := u.com.Styles.Status.Help.GetPaddingLeft()
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			break
		}
		require.Equal(t, wantCol, leadingSpaces(line),
			"expanded help row %d must align with the first row", i)
	}
}

// sgrLiteralPattern matches SGR fragments that must never appear as visible
// text, which is what happens when an ANSI string is styled a second time.
var sgrLiteralPattern = regexp.MustCompile(`\[[0-9;]*m`)

// drawStatusScreen draws the status bar into a fresh screen buffer.
func drawStatusScreen(t *testing.T, st *Status, w, h int) uv.ScreenBuffer {
	t.Helper()
	scr := uv.NewScreenBuffer(w, h)
	st.Draw(scr, uv.Rect(0, 0, w, h))
	return scr
}

// requireNoLiteralEscapes asserts the flattened screen text has no visible
// escape sequences in it.
func requireNoLiteralEscapes(t *testing.T, scr uv.ScreenBuffer) {
	t.Helper()
	plain := ansi.Strip(scr.Render())
	require.NotContains(t, plain, "\x1b", "flattened text must not contain raw escapes: %q", plain)
	require.NotContains(t, plain, "[38;2", "flattened text must not contain color escapes: %q", plain)
	require.Empty(t, sgrLiteralPattern.FindAllString(plain, -1),
		"flattened text must not contain literal SGR fragments: %q", plain)
}

// countUnderlinedCells returns the number of non-blank cells in area with
// the given underline style. A zero-width area yields zero.
func countUnderlinedCells(scr uv.ScreenBuffer, area image.Rectangle, underline uv.Underline) int {
	count := 0
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			c := scr.CellAt(x, y)
			if c == nil || strings.TrimSpace(c.Content) == "" {
				continue
			}
			if c.Style.Underline == underline {
				count++
			}
		}
	}
	return count
}

// helpSegRect returns the one-row screen rect of a help segment.
func helpSegRect(seg helpSegment, y int) image.Rectangle {
	return image.Rect(seg.start, y, seg.end, y+1)
}

// statusWithShortHelp returns a status bar with short help and its painted
// segments. It draws once so the help width and segment columns are set.
func statusWithShortHelp(t *testing.T, width int) (*Status, uv.ScreenBuffer) {
	t.Helper()
	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u
	st.SetWidth(width)
	scr := drawStatusScreen(t, st, width, 3)
	return st, scr
}

func TestStatusShortHelpMatchesBubblesView(t *testing.T) {
	t.Parallel()

	cases := []struct {
		width int
		mode  uiInputMode
		perm  permission.PermissionMode
	}{
		{width: 100, mode: uiInputModeCode},
		{width: 60, mode: uiInputModeCode},
		{width: 40, mode: uiInputModeCode},
		{width: 24, mode: uiInputModeCode},
		{width: 12, mode: uiInputModeCode},
		{width: 100, mode: uiInputModePlan, perm: permission.PermissionModeNormal},
	}
	for _, tc := range cases {
		u := newPrismTestUI()
		u.attachments = attachments.New(nil, attachments.Keymap{})
		st := u.status
		st.helpKm = u
		st.SetMode(tc.mode, tc.perm)
		st.SetWidth(tc.width)
		st.SetHelpHoverAt(-1, -1)
		drawStatusScreen(t, st, tc.width, 3)

		want := st.help.ShortHelpView(st.helpKm.ShortHelp())
		got, segs := st.shortHelpLine()
		require.Equal(t, want, got, "width=%d mode=%v: short help must render exactly like bubbles", tc.width, tc.mode)

		prevEnd := 0
		for i, seg := range segs {
			require.LessOrEqual(t, prevEnd, seg.start, "width=%d segment %d overlaps its neighbour", tc.width, i)
			require.Less(t, seg.start, seg.end, "width=%d segment %d must have a width", tc.width, i)
			prevEnd = seg.end
		}
	}
}

func TestStatusHelpHoverUnderlinesOnlyHoveredHint(t *testing.T) {
	t.Parallel()

	st, resting := statusWithShortHelp(t, 100)
	require.GreaterOrEqual(t, len(st.helpSegments), 2, "need at least two hints for this test")
	segs := append([]helpSegment(nil), st.helpSegments...)
	y := st.HelpArea().Min.Y

	restingArea := st.HelpArea()
	require.Zero(t, countUnderlinedCells(resting, restingArea, uv.UnderlineSingle),
		"resting help must not be underlined")

	target := 1
	mid := (segs[target].start + segs[target].end) / 2
	require.True(t, st.SetHelpHoverAt(mid, y), "hovering a hint must change the affordance")

	hovered := drawStatusScreen(t, st, 100, 3)
	requireNoLiteralEscapes(t, hovered)
	require.Equal(t, ansi.Strip(resting.Render()), ansi.Strip(hovered.Render()),
		"hover must not change the help text or its layout")
	require.Equal(t, restingArea, st.HelpArea(), "hover must not move the help hit rect")

	for i, seg := range segs {
		n := countUnderlinedCells(hovered, helpSegRect(seg, y), uv.UnderlineSingle)
		if i == target {
			require.Positive(t, n, "hovered hint must be underlined")
		} else {
			require.Zero(t, n, "hint %d must stay unchanged while hint %d is hovered", i, target)
		}
	}

	// Separators and padding between hints stay unchanged too.
	if target > 0 {
		gap := image.Rect(segs[target-1].end, y, segs[target].start, y+1)
		require.Zero(t, countUnderlinedCells(hovered, gap, uv.UnderlineSingle),
			"the separator before the hovered hint must not be underlined")
	}
	if target+1 < len(segs) {
		gap := image.Rect(segs[target].end, y, segs[target+1].start, y+1)
		require.Zero(t, countUnderlinedCells(hovered, gap, uv.UnderlineSingle),
			"the separator after the hovered hint must not be underlined")
	}

	// The help keeps its own colors; only the underline attribute is added.
	require.Contains(t, hovered.Render(), "\x1b[38;2", "hover must not strip the help's colors")
}

func TestStatusHelpHoverFullHelpUnderlinesWholeBar(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u
	st.SetWidth(100)
	st.ToggleHelp()

	resting := drawStatusScreen(t, st, 100, 8)
	area := st.HelpArea()
	require.False(t, area.Empty())
	requireNoLiteralEscapes(t, resting)
	require.Zero(t, countUnderlinedCells(resting, area, uv.UnderlineSingle))

	require.True(t, st.SetHelpHoverAt(area.Min.X, area.Min.Y))
	hovered := drawStatusScreen(t, st, 100, 8)
	requireNoLiteralEscapes(t, hovered)
	require.Positive(t, countUnderlinedCells(hovered, area, uv.UnderlineSingle),
		"full help hover must underline the bar")
	require.Equal(t, ansi.Strip(resting.Render()), ansi.Strip(hovered.Render()),
		"full help hover must not change layout")
}

func TestStatusHelpHoverAtSeparatorClearsAffordance(t *testing.T) {
	t.Parallel()

	st, _ := statusWithShortHelp(t, 100)
	require.GreaterOrEqual(t, len(st.helpSegments), 2)
	segs := append([]helpSegment(nil), st.helpSegments...)
	y := st.HelpArea().Min.Y

	require.True(t, st.SetHelpHoverAt((segs[0].start+segs[0].end)/2, y))
	require.True(t, st.helpHovered)
	require.Equal(t, 0, st.helpHoverSegment)

	// A separator column is not a hint, so the affordance clears.
	require.True(t, st.SetHelpHoverAt(segs[0].end, y), "moving onto a separator must repaint")
	require.False(t, st.helpHovered)
	require.Equal(t, -1, st.helpHoverSegment)
}

func TestStatusHelpHoverNoEscapesWhenTruncated(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u

	for _, width := range []int{60, 24, 12} {
		st.SetHelpHoverAt(-1, -1)
		st.SetWidth(width)
		resting := drawStatusScreen(t, st, width, 3)
		requireNoLiteralEscapes(t, resting)

		area := st.HelpArea()
		require.False(t, area.Empty(), "width=%d: help must publish a hit rect", width)
		if len(st.helpSegments) == 0 {
			require.False(t, st.SetHelpHoverAt(area.Min.X, area.Min.Y),
				"width=%d: no painted hint means no hover affordance", width)
			continue
		}

		seg := st.helpSegments[len(st.helpSegments)-1]
		require.True(t, st.SetHelpHoverAt((seg.start+seg.end)/2, area.Min.Y))
		hovered := drawStatusScreen(t, st, width, 3)
		requireNoLiteralEscapes(t, hovered)
		require.Equal(t, ansi.Strip(resting.Render()), ansi.Strip(hovered.Render()),
			"width=%d: hover must not change truncated layout", width)

		// No cell may spill past the drawable area.
		for row := 0; row < 3; row++ {
			for x := width; x < width+8; x++ {
				c := hovered.CellAt(x, row)
				require.True(t, c == nil || c.Content == "",
					"width=%d: content beyond area at %d,%d", width, x, row)
			}
		}
	}
}

func TestStatusHelpHoverRepaints(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.mouseHover = true
	u.View()

	area := u.status.HelpArea()
	require.False(t, area.Empty(), "the help hints must publish a pointer target")
	require.GreaterOrEqual(t, len(u.status.helpSegments), 2, "need at least two hints")
	segs := append([]helpSegment(nil), u.status.helpSegments...)
	restingLine := chromeContentLine(u.View().Content, area.Min.Y)

	point := image.Pt((segs[1].start+segs[1].end)/2, area.Min.Y)
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.Equal(t, "status-help", u.router().Hovered())
	require.True(t, u.status.helpHovered, "motion over a hint must set the affordance")
	require.Equal(t, 1, u.status.helpHoverSegment, "only the hint under the pointer is hovered")
	hoveredLine := chromeContentLine(u.View().Content, area.Min.Y)
	require.NotEqual(t, restingLine, hoveredLine, "hover must repaint the help hints")

	// Moving off the hints drops the affordance and repaints the plain bar.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: max(0, area.Min.Y-1)}))
	require.False(t, u.status.helpHovered, "leaving the help hints must clear the affordance")

	// Re-entering and clicking an actionable hint runs its own key action;
	// it must not toggle the full help bar.
	u.Update(tea.MouseMotionMsg(tea.Mouse{X: point.X, Y: point.Y}))
	require.True(t, u.status.helpHovered)
	binding, ok := u.status.HelpBindingAt(point.X, point.Y)
	require.True(t, ok, "a hovered short-help hint must carry its key binding")
	require.True(t, binding.Enabled())
	require.Equal(t, segs[1].binding.Keys(), binding.Keys())
	u.Update(tea.MouseClickMsg(tea.Mouse{X: point.X, Y: point.Y, Button: tea.MouseLeft}))
	require.False(t, u.status.ShowingAll(), "clicking a hint must not toggle full help")
}

func TestStatusHelpHoverUnderlinesHintWithBadge(t *testing.T) {
	t.Parallel()

	u := newPrismTestUI()
	u.attachments = attachments.New(nil, attachments.Keymap{})
	st := u.status
	st.helpKm = u
	st.SetWidth(100)
	st.SetMode(uiInputModePlan, permission.PermissionModeNormal)

	resting := drawStatusScreen(t, st, 100, 3)
	require.GreaterOrEqual(t, len(st.helpSegments), 2, "need at least two hints for this test")
	segs := append([]helpSegment(nil), st.helpSegments...)
	y := st.HelpArea().Min.Y

	// The badge shifts the hints right; hit testing must follow.
	require.True(t, st.SetHelpHoverAt((segs[1].start+segs[1].end)/2, y))
	hovered := drawStatusScreen(t, st, 100, 3)
	requireNoLiteralEscapes(t, hovered)
	require.Equal(t, ansi.Strip(resting.Render()), ansi.Strip(hovered.Render()),
		"hover must not shift the badge or hints")
	require.Positive(t, countUnderlinedCells(hovered, helpSegRect(segs[1], y), uv.UnderlineSingle),
		"the hovered hint after the badge must be underlined")
	require.Zero(t, countUnderlinedCells(hovered, helpSegRect(segs[0], y), uv.UnderlineSingle),
		"the first hint must stay unchanged")
}
