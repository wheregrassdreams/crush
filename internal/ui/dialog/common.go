package dialog

import (
	"cmp"
	"image"
	"image/color"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// dialogInputTextWidth returns the text-area width for a dialog input so
// that the input frame, its prompt (e.g. "> "), the text, and a trailing
// cursor cell all fit within contentWidth. The prompt is rendered outside
// the text area, so it must be subtracted or long values wrap past the
// dialog border.
func dialogInputTextWidth(t *styles.Styles, input textinput.Model, contentWidth int) int {
	const cursorPadding = 1
	return max(0, contentWidth-
		t.Dialog.InputPrompt.GetHorizontalFrameSize()-
		lipgloss.Width(input.Prompt)-
		cursorPadding)
}

// hasHoverableItem reports whether the list holds any row that accepts
// hover. Dialogs use it for [HoverDialog.HandlesHover]: motion tracking is
// only worth requesting while there is something to highlight.
func hasHoverableItem(l *list.List) bool {
	for i := 0; i < l.Len(); i++ {
		if _, ok := l.ItemAt(i).(list.Hoverable); ok {
			return true
		}
	}
	return false
}

// clickListItem maps a left click inside a dialog list to the row under the
// pointer, selects it, and runs activate for that row. It returns nil (the
// zero Action) when the click is outside the list, past the scrollbar
// column, on a gap row, or uses a non-left button.
//
// Activation is deliberately the same callback the dialog's Enter key uses,
// so pointer and keyboard cannot drift apart.
func clickListItem(l *list.List, area image.Rectangle, msg tea.MouseClickMsg, activate func(index int) Action) Action {
	if msg.Button != tea.MouseLeft {
		return nil
	}
	area.Max.X = min(area.Max.X, area.Min.X+l.Width())
	point := image.Pt(msg.X, msg.Y)
	if !point.In(area) {
		return nil
	}
	index, _ := l.ItemIndexAtPosition(point.X-area.Min.X, point.Y-area.Min.Y)
	if index < 0 {
		return nil
	}
	l.Focus()
	l.SetSelected(index)
	l.ScrollToSelected()
	return activate(index)
}

// hoverListItem updates the hover target of a dialog list from a mouse
// event. area is the list's screen rectangle; the list width is clamped so
// the scrollbar column is not treated as a row.
func hoverListItem(l *list.List, area image.Rectangle, msg tea.MouseMotionMsg) bool {
	area.Max.X = min(area.Max.X, area.Min.X+l.Width())
	if !image.Pt(msg.X, msg.Y).In(area) {
		return l.ClearHover()
	}
	return l.HoverAt(msg.X-area.Min.X, msg.Y-area.Min.Y)
}

// textInputIndexAt maps a display column inside a text input's rendered row
// to the byte index textinput.SetCursor expects. The prompt is rendered
// before the value and a long value may be horizontally scrolled, so both
// are accounted for.
func textInputIndexAt(input *textinput.Model, column int) int {
	column -= lipgloss.Width(input.Prompt)
	if column <= 0 {
		return 0
	}
	value := input.Value()
	view := strings.TrimRight(ansi.Strip(input.View()), " ")
	if prompt := ansi.Strip(input.Prompt); prompt != "" {
		view = strings.TrimPrefix(view, prompt)
	}
	start := 0
	if view != "" {
		if index := strings.Index(value, view); index >= 0 {
			start = index
		}
	}
	return start + textIndexAtColumn(view, column)
}

// textIndexAtColumn returns the byte offset of the character covering the
// display column, clamped to the end of s.
func textIndexAtColumn(s string, column int) int {
	width := 0
	for index, r := range s {
		w := ansi.StringWidth(string(r))
		if column < width+w {
			return index
		}
		width += w
	}
	return len(s)
}

// dialogCenterRect returns the screen rectangle a centered dialog view
// occupies, matching [DrawCenterCursor].
func dialogCenterRect(area image.Rectangle, view string) image.Rectangle {
	width, height := lipgloss.Size(view)
	return common.CenterRect(area, min(width, area.Dx()), min(height, area.Dy()))
}

// backdrop records the frame a lightweight dialog painted so a click on the
// backdrop can dismiss it. Dialogs opt in by embedding it and checking
// [backdrop.clickedOutside] before handling other clicks; modal dialogs that
// require an explicit choice never embed it.
type backdrop struct {
	frame image.Rectangle
}

// setFrame records the painted frame for backdrop hit testing.
func (b *backdrop) setFrame(area image.Rectangle, view string) {
	b.frame = dialogCenterRect(area, view)
}

// ClosesOnBackdrop implements [BackdropCloser].
func (*backdrop) ClosesOnBackdrop() bool { return true }

// clickedOutside reports whether msg is a left click outside the last
// painted frame.
func (b *backdrop) clickedOutside(msg tea.MouseClickMsg) bool {
	if msg.Button != tea.MouseLeft || b.frame.Empty() {
		return false
	}
	return !image.Pt(msg.X, msg.Y).In(b.frame)
}

// dialogListArea computes the screen rectangle of a dialog's list body from
// the rendered dialog view. The list is laid out from the bottom of the
// dialog so a body that shrinks with its content stays anchored above the
// help line.
func dialogListArea(
	area image.Rectangle,
	view, bodyView, helpView string,
	viewStyle, bodyStyle lipgloss.Style,
	bodyWidth, bodyHeight int,
) image.Rectangle {
	viewWidth, viewHeight := lipgloss.Size(view)
	dialogArea := common.CenterRect(area, min(viewWidth, area.Dx()), min(viewHeight, area.Dy()))
	bodyViewTop := dialogArea.Max.Y -
		viewStyle.GetMarginBottom() -
		viewStyle.GetBorderBottomSize() -
		viewStyle.GetPaddingBottom() -
		lipgloss.Height(helpView) -
		lipgloss.Height(bodyView)
	bodyMin := image.Pt(
		dialogArea.Min.X+
			viewStyle.GetMarginLeft()+
			viewStyle.GetBorderLeftSize()+
			viewStyle.GetPaddingLeft()+
			bodyStyle.GetMarginLeft()+
			bodyStyle.GetBorderLeftSize()+
			bodyStyle.GetPaddingLeft(),
		bodyViewTop+
			bodyStyle.GetMarginTop()+
			bodyStyle.GetBorderTopSize()+
			bodyStyle.GetPaddingTop(),
	)
	return image.Rect(
		bodyMin.X,
		bodyMin.Y,
		bodyMin.X+bodyWidth,
		bodyMin.Y+bodyHeight,
	).Intersect(dialogArea).Intersect(area)
}

// sizer is satisfied by any list type that can report its total content
// height and accept a viewport size. Both *list.List and *list.FilterableList
// (and wrappers embedding them) implement this.
type sizer interface {
	TotalHeight() int
	SetSize(width, height int)
}

// sizeDialogList computes the list dimensions within a dialog and calls
// l.SetSize. It accounts for the title, input, help, and view frame sizes
// so callers don't have to repeat the arithmetic. The scrollbar column is
// reserved only when content overflows the viewport.
//
// Returns listHeight, listTotalHeight, and listWidth for callers that need
// them (e.g. to pass to joinScrollbar or applyInfoColumnVisibility).
//
// Parameters:
//   - t: styles for frame/border measurements.
//   - l: the list to size.
//   - innerWidth: dialog content width (total minus View horizontal frame).
//   - dialogHeight: total dialog content height (already clamped).
func sizeDialogList(t *styles.Styles, l sizer, innerWidth, dialogHeight int) (listHeight, listTotalHeight, listWidth int) {
	heightOffset := t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight +
		t.Dialog.InputPrompt.GetVerticalFrameSize() + inputContentHeight +
		t.Dialog.HelpView.GetVerticalFrameSize() +
		t.Dialog.View.GetVerticalFrameSize()

	listHeight = max(0, dialogHeight-heightOffset)
	listTotalHeight = l.TotalHeight()

	// Reserve one column for the scrollbar only when it will actually
	// show, so the list otherwise spans the full content width.
	scrollbarWidth := 0
	if listTotalHeight > listHeight {
		scrollbarWidth = 1
	}
	listWidth = max(0, innerWidth-scrollbarWidth)
	l.SetSize(listWidth, listHeight)
	return listHeight, listTotalHeight, listWidth
}

// joinScrollbar appends a vertical scrollbar to the right of view when the
// content overflows its viewport, and returns view unchanged otherwise.
// contentSize is the total content height, viewportSize the visible height,
// and offset the current scroll position.
//
// This is the non-interactive path. List dialogs use [ListRegion] instead;
// the remaining viewport-based dialogs (arguments, permissions) still paint
// through this helper and have no track-click or thumb-drag handling yet.
func joinScrollbar(t *styles.Styles, view string, height, contentSize, viewportSize, offset int) string {
	if sb := common.Scrollbar(t, height, contentSize, viewportSize, offset); sb != "" {
		return lipgloss.JoinHorizontal(lipgloss.Top, view, sb)
	}
	return view
}

// ListRegion is the interactive scrollbar of one dialog list. It stores the
// geometry painted by the last Draw, so track clicks and thumb drags use the
// same rows that are on screen. The list's screen rectangle stays owned by
// the dialog and is passed to every event, since hover, wheel, and clicks
// already read that one rectangle.
type ListRegion struct {
	geo      common.ScrollbarGeometry
	dragging bool
	grab     int // rows from the thumb top where the drag started
	hovered  bool
}

// JoinScrollbar paints the list view with this region's scrollbar and
// records the geometry used, so the next pointer event hit-tests exactly the
// painted rows. It is the interactive counterpart of [joinScrollbar].
func (r *ListRegion) JoinScrollbar(t *styles.Styles, view string, height, contentSize, viewportSize, offset int) string {
	r.geo = common.NewScrollbarGeometry(height, contentSize, viewportSize, offset)
	if sb := common.ScrollbarGeometryRows(t, r.geo, common.ScrollbarStateFor(r.hovered, r.dragging)); sb != "" {
		return lipgloss.JoinHorizontal(lipgloss.Top, view, sb)
	}
	return view
}

// ScrollbarRect returns the screen rectangle of the painted scrollbar column
// within area, or the zero rectangle when no bar is shown.
func (r *ListRegion) ScrollbarRect(area image.Rectangle) image.Rectangle {
	if area.Empty() || !r.geo.Visible() {
		return image.Rectangle{}
	}
	bar := r.geo.Rect(image.Pt(area.Max.X-1, area.Min.Y))
	if bar.Dy() > area.Dy() {
		bar.Max.Y = area.Min.Y + area.Dy()
	}
	return bar
}

// HandleClick consumes a click on the scrollbar: pressing the thumb starts a
// drag, pressing the track pages toward the pointer. It reports whether the
// click hit the bar, in which case the caller must not treat it as a row
// click.
func (r *ListRegion) HandleClick(l *list.List, area image.Rectangle, msg tea.MouseClickMsg) bool {
	bar := r.ScrollbarRect(area)
	if msg.Button != tea.MouseLeft || !image.Pt(msg.X, msg.Y).In(bar) {
		return false
	}
	row := msg.Y - bar.Min.Y
	switch r.geo.HitTest(0, row) {
	case common.ScrollbarHitThumb:
		r.dragging = true
		r.grab = row - r.geo.ThumbTop
	case common.ScrollbarHitTrack:
		r.dragging = false
		if direction := r.geo.PageDirection(row); direction != 0 {
			l.ScrollBy(direction * max(1, r.geo.ViewportSize))
		}
	default:
		return false
	}
	return true
}

// HandleMotion continues a captured thumb drag, or updates the row and
// scrollbar hover states. It reports whether the scrollbar claimed the
// motion.
func (r *ListRegion) HandleMotion(l *list.List, area image.Rectangle, msg tea.MouseMotionMsg) bool {
	if r.dragging {
		target := r.geo.OffsetForThumbTop(msg.Y - area.Min.Y - r.grab)
		if delta := target - l.Offset(); delta != 0 {
			l.ScrollBy(delta)
		}
		return true
	}

	bar := r.ScrollbarRect(area)
	r.hovered = false
	if !bar.Empty() && image.Pt(msg.X, msg.Y).In(bar) {
		r.hovered = r.geo.HitTest(0, msg.Y-bar.Min.Y) != common.ScrollbarHitNone
	}
	if r.hovered {
		l.ClearHover()
		return true
	}
	hoverListItem(l, area, msg)
	return false
}

// HandleRelease ends a captured thumb drag and reports whether one was
// active. The router delivers the release even when the pointer left the
// bar.
func (r *ListRegion) HandleRelease() bool {
	wasDragging := r.dragging
	r.dragging = false
	r.grab = 0
	return wasDragging
}

// ClearHover drops the scrollbar hover affordance.
func (r *ListRegion) ClearHover() {
	r.hovered = false
}

// Maximum share of a list row width the secondary info column may take
// before it is hidden entirely, so it never crowds out the item name.
// Command shortcuts are small and non-essential, so they yield sooner
// than the larger, more useful session timestamps.
const (
	sessionInfoMaxPercent = 35
	commandInfoMaxPercent = 25
)

// infoColumnItem is a list item with a secondary info column (a session
// timestamp, a command shortcut) that can be hidden when space is tight.
type infoColumnItem interface {
	// InfoText returns the raw info string, or "" when there is none.
	InfoText() string
	// SetHideInfo toggles whether the info column is rendered.
	SetHideInfo(bool)
}

// applyInfoColumnVisibility hides the secondary info column across every
// item uniformly when its widest entry would take more than maxPercent of
// rowWidth, so item names keep their room. It returns once rowWidth grows
// enough for the widest entry to fit within the budget again.
func applyInfoColumnVisibility(items []list.Item, rowWidth, maxPercent int) {
	widest := 0
	for _, it := range items {
		if ic, ok := it.(infoColumnItem); ok {
			if info := ic.InfoText(); info != "" {
				widest = max(widest, lipgloss.Width(" "+info+" "))
			}
		}
	}
	hide := rowWidth > 0 && widest*100 > rowWidth*maxPercent
	for _, it := range items {
		if ic, ok := it.(infoColumnItem); ok {
			ic.SetHideInfo(hide)
		}
	}
}

// renderDialogHelp renders keybind hints as a single padded footer line at
// contentWidth (the dialog's inner width: total minus the View border). The
// hints are packed greedily and truncated with an ellipsis so the line never
// wraps or overflows the border, and never ends on a dangling separator.
func renderDialogHelp(t *styles.Styles, h *help.Model, km help.KeyMap, contentWidth int) string {
	textWidth := max(0, contentWidth-t.Dialog.HelpView.GetHorizontalFrameSize())
	return t.Dialog.HelpView.Render(shortHelpLine(h, km.ShortHelp(), textWidth))
}

// shortHelpLine builds a single-line short help view truncated to width.
// It reimplements the bubbles help packing to avoid a component bug where
// items are kept even when they overflow (when the ellipsis itself does not
// fit), and to guarantee the line ends cleanly rather than on a separator.
func shortHelpLine(h *help.Model, bindings []key.Binding, width int) string {
	if width <= 0 {
		return ""
	}
	sep := h.Styles.ShortSeparator.Inline(true).Render(h.ShortSeparator)
	ellipsis := h.Styles.Ellipsis.Inline(true).Render(cmp.Or(h.Ellipsis, "…"))

	var b strings.Builder
	total := 0
	for _, kb := range bindings {
		if !kb.Enabled() {
			continue
		}
		seg := ""
		if total > 0 {
			seg = sep
		}
		seg += h.Styles.ShortKey.Inline(true).Render(kb.Help().Key) + " " +
			h.Styles.ShortDesc.Inline(true).Render(kb.Help().Desc)
		w := lipgloss.Width(seg)
		if total+w > width {
			// The next item doesn't fit; add an ellipsis if there's room.
			// The separator belongs to this dropped item, so what we've
			// written already ends on a real hint, not a dangling dot. A
			// leading space joins the ellipsis to prior hints, but only
			// when there are prior hints.
			tail := ellipsis
			if total > 0 {
				tail = " " + ellipsis
			}
			if total+lipgloss.Width(tail) <= width {
				b.WriteString(tail)
			}
			break
		}
		total += w
		b.WriteString(seg)
	}
	return b.String()
}

// InputCursor adjusts the cursor position for an input field within a dialog.
func InputCursor(t *styles.Styles, cur *tea.Cursor) *tea.Cursor {
	if cur != nil {
		titleStyle := t.Dialog.Title
		dialogStyle := t.Dialog.View
		inputStyle := t.Dialog.InputPrompt
		// Adjust cursor position to account for dialog layout
		cur.X += inputStyle.GetBorderLeftSize() +
			inputStyle.GetMarginLeft() +
			inputStyle.GetPaddingLeft() +
			dialogStyle.GetBorderLeftSize() +
			dialogStyle.GetPaddingLeft() +
			dialogStyle.GetMarginLeft()
		cur.Y += titleStyle.GetVerticalFrameSize() +
			inputStyle.GetBorderTopSize() +
			inputStyle.GetMarginTop() +
			inputStyle.GetPaddingTop() +
			inputStyle.GetBorderBottomSize() +
			inputStyle.GetMarginBottom() +
			inputStyle.GetPaddingBottom() +
			dialogStyle.GetPaddingTop() +
			dialogStyle.GetMarginTop() +
			dialogStyle.GetBorderTopSize()
	}
	return cur
}

// adjustOnboardingInputCursor removes the dialog view frame offset from an
// input cursor. Onboarding dialogs render without Dialog.View frame, while
// InputCursor includes that frame offset for regular dialogs.
func adjustOnboardingInputCursor(t *styles.Styles, cur *tea.Cursor) *tea.Cursor {
	if cur == nil {
		return nil
	}

	dialogStyle := t.Dialog.View
	cur.X -= dialogStyle.GetBorderLeftSize() +
		dialogStyle.GetPaddingLeft() +
		dialogStyle.GetMarginLeft()
	cur.Y -= dialogStyle.GetBorderTopSize() +
		dialogStyle.GetPaddingTop() +
		dialogStyle.GetMarginTop()
	return cur
}

// renameCursorOffset adjusts a cursor returned by an inline list item's
// text input so it lands at the correct screen position inside a dialog
// that is showing a rename prompt. The math accounts for the dialog
// border/padding/margin, the input prompt frame, and the height of the
// confirmation message rendered above the list. visibleStart and
// visibleEnd are the list's VisibleItemIndices; selectedIndex is the
// list's Selected index. The cursor Y is advanced one row per item
// between visibleStart and selectedIndex.
func renameCursorOffset(
	t *styles.Styles,
	cur *tea.Cursor,
	messageHeight int,
	visibleStart, visibleEnd, selectedIndex int,
) *tea.Cursor {
	if cur == nil {
		return nil
	}
	titleStyle := t.Dialog.Sessions.RenamingingTitle
	dialogStyle := t.Dialog.Sessions.RenamingView
	inputStyle := t.Dialog.InputPrompt

	cur.X += inputStyle.GetBorderLeftSize() +
		inputStyle.GetMarginLeft() +
		inputStyle.GetPaddingLeft() +
		dialogStyle.GetBorderLeftSize() +
		dialogStyle.GetPaddingLeft() +
		dialogStyle.GetMarginLeft()
	cur.Y += titleStyle.GetVerticalFrameSize() +
		inputStyle.GetBorderTopSize() +
		inputStyle.GetMarginTop() +
		inputStyle.GetPaddingTop() +
		inputStyle.GetBorderBottomSize() +
		inputStyle.GetMarginBottom() +
		inputStyle.GetPaddingBottom() +
		dialogStyle.GetPaddingTop() +
		dialogStyle.GetBorderTopSize() +
		messageHeight - 1

	for i := visibleStart; i <= visibleEnd && i != selectedIndex && selectedIndex > -1; i++ {
		cur.Y++
	}
	return cur
}

// RenderContext is a dialog rendering context that can be used to render
// common dialog layouts.
type RenderContext struct {
	// Styles is the styles to use for rendering.
	Styles *styles.Styles
	// TitleStyle is the style of the dialog title by default it uses Styles.Dialog.Title
	TitleStyle lipgloss.Style
	// ViewStyle is the style of the dialog title by default it uses Styles.Dialog.View
	ViewStyle lipgloss.Style
	// TitleGradientFromColor is the color the title gradient starts by default
	// its Styles.Dialog.TitleGradFromColor
	TitleGradientFromColor color.Color
	// TitleGradientToColor is the color the title gradient ends by default its
	// Styles.Dialog.TitleGradToColor
	TitleGradientToColor color.Color
	// Width is the total width of the dialog including any margins, borders,
	// and paddings.
	Width int
	// Gap is the gap between content parts. Zero means no gap.
	Gap int
	// Title is the title of the dialog. This will be styled using the default
	// dialog title style and prepended to the content parts slice.
	Title string
	// TitleInfo is additional information to display next to the title. This
	// part is displayed as is, any styling must be applied before setting this
	// field.
	TitleInfo string
	// Parts are the rendered parts of the dialog.
	Parts []string
	// Help is the fully rendered help footer line. Produce it with
	// renderDialogHelp so it is sized and padded consistently; it is
	// appended as-is without further styling.
	Help string
	// IsOnboarding indicates whether to render the dialog as part of the
	// onboarding flow. This means that the content will be rendered at the
	// bottom left of the screen.
	IsOnboarding bool
}

// NewRenderContext creates a new RenderContext with the provided styles and width.
func NewRenderContext(t *styles.Styles, width int) *RenderContext {
	return &RenderContext{
		Styles:                 t,
		TitleStyle:             t.Dialog.Title,
		ViewStyle:              t.Dialog.View,
		TitleGradientFromColor: t.Dialog.TitleGradFromColor,
		TitleGradientToColor:   t.Dialog.TitleGradToColor,
		Width:                  width,
		Parts:                  []string{},
	}
}

// AddPart adds a rendered part to the dialog.
func (rc *RenderContext) AddPart(part string) {
	if len(part) > 0 {
		rc.Parts = append(rc.Parts, part)
	}
}

// Render renders the dialog using the provided context.
func (rc *RenderContext) Render() string {
	titleStyle := rc.TitleStyle
	dialogStyle := rc.ViewStyle.Width(rc.Width)

	var parts []string

	if len(rc.Title) > 0 {
		contentWidth := rc.Width - dialogStyle.GetHorizontalFrameSize() -
			titleStyle.GetHorizontalFrameSize()
		titleInfo := rc.TitleInfo
		titleInfoWidth := lipgloss.Width(titleInfo)
		// Drop the title info entirely when it can't sit beside the title
		// text with at least a one-cell gap. Title info is often styled
		// (e.g. radio toggles with backgrounds and padding); truncating it
		// mid-segment leaves broken colored fragments, so hide it instead.
		if titleInfoWidth > 0 && lipgloss.Width(rc.Title)+1+titleInfoWidth > contentWidth {
			titleInfo = ""
			titleInfoWidth = 0
		}
		title := common.DialogTitle(rc.Styles, rc.Title,
			max(0, contentWidth-titleInfoWidth), rc.TitleGradientFromColor, rc.TitleGradientToColor)
		if len(titleInfo) > 0 {
			title += titleInfo
		}
		parts = append(parts, titleStyle.Render(title))
		if rc.Gap > 0 {
			parts = append(parts, make([]string, rc.Gap)...)
		}
	}

	if rc.Gap <= 0 {
		parts = append(parts, rc.Parts...)
	} else {
		for i, p := range rc.Parts {
			if len(p) > 0 {
				parts = append(parts, p)
			}
			if i < len(rc.Parts)-1 {
				parts = append(parts, make([]string, rc.Gap)...)
			}
		}
	}

	if len(rc.Help) > 0 {
		if rc.Gap > 0 {
			parts = append(parts, make([]string, rc.Gap)...)
		}
		parts = append(parts, rc.Help)
	}

	content := strings.Join(parts, "\n")
	if rc.IsOnboarding {
		return content
	}
	return dialogStyle.Render(content)
}
