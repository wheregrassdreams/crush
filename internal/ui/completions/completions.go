package completions

import (
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/ordered"
)

const (
	minHeight = 1
	maxHeight = 10
	minWidth  = 10
	maxWidth  = 100

	tierExactName = iota
	tierPrefixName
	tierPathSegment
	tierFallback
)

// SelectionMsg is sent when a completion is selected.
type SelectionMsg[T any] struct {
	Value T
}

// ClosedMsg is sent when the completions are closed.
type ClosedMsg struct{}

// CompletionItemsLoadedMsg is sent when files have been loaded for completions.
type CompletionItemsLoadedMsg struct {
	Files []FileCompletionValue
}

// Completions represents the completions popup component.
type Completions struct {
	// Popup dimensions
	width  int
	height int

	// State
	open  bool
	query string

	// Key bindings
	keyMap KeyMap

	// List component
	list *list.FilterableList

	// View state. Both views share the same list, query, selection, and
	// scroll offset; only the rows and drawing direction differ.
	view     completionView
	treeRoot *treeNode

	// Styling
	normalStyle  lipgloss.Style
	focusedStyle lipgloss.Style
	hoverStyle   lipgloss.Style
	matchStyle   lipgloss.Style
	// scrollbarStyles supplies the theme scrollbar styles. It is optional
	// so callers that build a popup directly still get a readable bar; the
	// UI replaces it on construction and every theme change.
	scrollbarStyles *styles.Styles

	// Scrollbar pointer interaction state. The geometry is derived from the
	// painted list on every event/render so hit testing never uses a stale
	// thumb after a scroll.
	scrollbarHovered  bool
	scrollbarDragging bool
	scrollbarGrab     int

	allItems []list.FilterableItem
	filtered []list.FilterableItem
}

type namePriorityRule struct {
	tier  int
	match func(pathLower, baseLower, stemLower, queryLower string) bool
}

var namePriorityRules = []namePriorityRule{
	{
		tier: tierExactName,
		match: func(_ string, baseLower, stemLower, queryLower string) bool {
			return baseLower == queryLower || stemLower == queryLower
		},
	},
	{
		tier: tierPrefixName,
		match: func(_ string, baseLower, _ string, queryLower string) bool {
			return strings.HasPrefix(baseLower, queryLower)
		},
	},
	{
		tier: tierPathSegment,
		match: func(pathLower, _ string, _ string, queryLower string) bool {
			return hasPathSegment(pathLower, queryLower)
		},
	},
}

// New creates a new completions component.
func New(normalStyle, focusedStyle, hoverStyle, matchStyle lipgloss.Style) *Completions {
	l := list.NewFilterableList()
	l.SetGap(0)
	l.SetReverse(true)

	return &Completions{
		keyMap:       DefaultKeyMap(),
		list:         l,
		normalStyle:  normalStyle,
		focusedStyle: focusedStyle,
		hoverStyle:   hoverStyle,
		matchStyle:   matchStyle,
	}
}

// SetStyles updates the styles used when rendering completion items.
// Existing items are not restyled; subsequent SetItems calls pick up the
// new styles.
func (c *Completions) SetStyles(normalStyle, focusedStyle, hoverStyle, matchStyle lipgloss.Style) {
	c.normalStyle = normalStyle
	c.focusedStyle = focusedStyle
	c.hoverStyle = hoverStyle
	c.matchStyle = matchStyle
	// Items loaded already copied the old styles.
	for _, item := range c.allItems {
		if ci, ok := item.(*CompletionItem); ok {
			ci.setStyles(normalStyle, focusedStyle, hoverStyle, matchStyle)
		}
	}
	if c.view == viewTree {
		for _, item := range c.filtered {
			if ci, ok := item.(*CompletionItem); ok {
				ci.setStyles(normalStyle, focusedStyle, hoverStyle, matchStyle)
			}
		}
	}
}

// SetScrollbarStyles sets the theme styles used to paint the scrollbar.
func (c *Completions) SetScrollbarStyles(s *styles.Styles) {
	c.scrollbarStyles = s
}

// scrollbarStyleSet returns the styles used to paint the bar, falling back
// to the default theme when a test or caller built the popup directly.
func (c *Completions) scrollbarStyleSet() *styles.Styles {
	if c.scrollbarStyles == nil {
		sty := styles.CharmtonePantera()
		c.scrollbarStyles = &sty
	}
	return c.scrollbarStyles
}

// IsOpen returns whether the completions popup is open.
func (c *Completions) IsOpen() bool {
	return c.open
}

// Query returns the current filter query.
func (c *Completions) Query() string {
	return c.query
}

// Offset returns the list's vertical scroll offset in lines.
func (c *Completions) Offset() int {
	return c.list.Offset()
}

// Selected returns the selected completion index, or -1 when none is
// selected.
func (c *Completions) Selected() int {
	return c.list.Selected()
}

// Size returns the visible size of the popup.
func (c *Completions) Size() (width, height int) {
	visible := len(c.filtered)
	width = c.width
	if c.scrollbarGeometry().Visible() {
		width += 1
	}
	return width, min(visible, c.height)
}

// scrollbarGeometry returns the geometry of the painted scrollbar. The popup
// is reversed, so visually rows are flipped, but Offset stays in content
// order: offset 0 is the first completion and the maximum offset is the
// last one. All completion rows are single lines, so len(filtered) is the
// exact content height without rendering the list.
func (c *Completions) scrollbarGeometry() common.ScrollbarGeometry {
	if !c.open || len(c.filtered) == 0 {
		return common.ScrollbarGeometry{}
	}
	height := min(len(c.filtered), c.height)
	return common.NewScrollbarGeometry(height, len(c.filtered), height, c.list.Offset())
}

// scrollbarHit classifies a popup-local pointer cell. The bar occupies the
// extra column to the right of the list when it is visible.
func (c *Completions) scrollbarHit(x, y int) common.ScrollbarHit {
	geo := c.scrollbarGeometry()
	if !geo.Visible() {
		return common.ScrollbarHitNone
	}
	return geo.HitTest(x-c.width, y)
}

// ScrollbarRect returns the screen rectangle of the painted scrollbar
// column within area, or the zero rectangle when no bar is shown.
func (c *Completions) ScrollbarRect(area image.Rectangle) image.Rectangle {
	if area.Empty() || !c.scrollbarGeometry().Visible() {
		return image.Rectangle{}
	}
	return c.scrollbarGeometry().Rect(image.Pt(area.Max.X-1, area.Min.Y))
}

// KeyMap returns the key bindings.
func (c *Completions) KeyMap() KeyMap {
	return c.keyMap
}

// Open opens the completions with file items from the filesystem. Files that
// hostFiles names, the host application's open files, are listed first. It
// is called off the UI goroutine.
func (c *Completions) Open(depth, limit int, hostFiles func() []string) tea.Cmd {
	return func() tea.Msg {
		// hostFiles is optional: the ACP frontend has no host application
		// list, and callers that only need filesystem completions pass nil.
		var open []string
		if hostFiles != nil {
			open = hostFiles()
		}
		return CompletionItemsLoadedMsg{
			Files: loadFiles(depth, limit, open),
		}
	}
}

// SetItems sets the completion candidates and rebuilds the list.
func (c *Completions) SetItems(files []FileCompletionValue) {
	items := make([]list.FilterableItem, 0, len(files))

	// Add files first.
	for _, file := range files {
		item := NewCompletionItem(
			file.Path,
			file,
			c.normalStyle,
			c.focusedStyle,
			c.hoverStyle,
			c.matchStyle,
		)
		items = append(items, item)
	}

	c.open = true
	c.query = ""
	c.view = viewFuzzy
	c.treeRoot = buildTree(files)
	c.allItems = items
	c.filtered = append([]list.FilterableItem(nil), items...)
	c.list.SetReverse(true)
	c.list.SetItems(c.filtered...)
	c.list.SetFilter("")
	c.list.Focus()
	c.scrollbarHovered = false
	c.scrollbarDragging = false
	c.scrollbarGrab = 0

	c.width = maxWidth
	c.height = ordered.Clamp(len(items), int(minHeight), int(maxHeight))
	c.list.SetSize(c.width, c.height)
	c.list.SelectFirst()
	c.list.ScrollToSelected()

	c.updateSize()
}

// Close closes the completions popup.
func (c *Completions) Close() {
	c.open = false
	c.scrollbarHovered = false
	c.scrollbarDragging = false
	c.scrollbarGrab = 0
}

// Filter filters the completions with the given query.
func (c *Completions) Filter(query string) {
	if !c.open {
		return
	}

	if query == c.query {
		return
	}

	if c.view == viewTree {
		selected := c.selectedPath()
		c.query = query
		c.showTree(selected)
		return
	}

	c.query = query
	c.applyNamePriorityFilter(query)

	c.updateSize()
}

func (c *Completions) applyNamePriorityFilter(query string) {
	if query == "" {
		c.filtered = append([]list.FilterableItem(nil), c.allItems...)
		c.list.SetItems(c.filtered...)
		c.list.SetFilter("")
		return
	}

	c.list.SetItems(c.allItems...)
	c.list.SetFilter(query)
	raw := c.list.FilteredItems()
	filtered := make([]list.FilterableItem, 0, len(raw))
	for _, item := range raw {
		filterable, ok := item.(list.FilterableItem)
		if !ok {
			continue
		}
		filtered = append(filtered, filterable)
	}

	queryLower := strings.ToLower(strings.TrimSpace(query))
	slices.SortStableFunc(filtered, func(a, b list.FilterableItem) int {
		return namePriorityTier(a.Filter(), queryLower) - namePriorityTier(b.Filter(), queryLower)
	})
	c.filtered = filtered
	c.list.SetItems(c.filtered...)
}

func namePriorityTier(path, queryLower string) int {
	if queryLower == "" {
		return tierFallback
	}

	pathLower := strings.ToLower(path)
	baseLower := strings.ToLower(filepath.Base(strings.ReplaceAll(path, `\`, `/`)))
	stemLower := strings.TrimSuffix(baseLower, filepath.Ext(baseLower))
	for _, rule := range namePriorityRules {
		if rule.match(pathLower, baseLower, stemLower, queryLower) {
			return rule.tier
		}
	}
	return tierFallback
}

func hasPathSegment(pathLower, queryLower string) bool {
	return slices.Contains(strings.FieldsFunc(pathLower, func(r rune) bool {
		return r == '/' || r == '\\'
	}), queryLower)
}

// HoverAt moves the pointer highlight to the row at viewport cell (x, y),
// or raises the scrollbar affordance when the pointer is on the bar. It
// reports whether the highlight changed.
func (c *Completions) HoverAt(x, y int) bool {
	if !c.open {
		return false
	}
	changed := false
	if c.scrollbarHit(x, y) != common.ScrollbarHitNone {
		if c.list.ClearHover() {
			changed = true
		}
		if !c.scrollbarHovered {
			c.scrollbarHovered = true
			changed = true
		}
		return changed
	}
	if c.scrollbarHovered {
		c.scrollbarHovered = false
		changed = true
	}
	if c.list.HoverAt(x, y) {
		changed = true
	}
	return changed
}

// ClearHover removes the pointer highlight from the list and scrollbar. It
// reports whether anything was highlighted.
func (c *Completions) ClearHover() bool {
	changed := c.list.ClearHover()
	if c.scrollbarHovered {
		c.scrollbarHovered = false
		changed = true
	}
	return changed
}

// HandleScrollbarPress consumes a press at popup-local cell (x, y) when it
// lands on the scrollbar. Pressing the thumb starts a drag; pressing the
// track pages toward the pointer. It reports whether the press hit the bar
// so the caller must not select the row beside it.
func (c *Completions) HandleScrollbarPress(x, y int) bool {
	hit := c.scrollbarHit(x, y)
	if hit == common.ScrollbarHitNone {
		return false
	}
	geo := c.scrollbarGeometry()
	c.scrollbarHovered = true
	switch hit {
	case common.ScrollbarHitThumb:
		c.scrollbarDragging = true
		c.scrollbarGrab = y - geo.ThumbTop
	case common.ScrollbarHitTrack:
		c.scrollbarDragging = false
		if direction := geo.PageDirection(y); direction != 0 {
			c.ScrollBy(direction * max(1, geo.ViewportSize))
		}
	}
	return true
}

// HandleScrollbarDrag moves a captured thumb to popup-local row y,
// scrolling proportionally through the content. It reports whether a drag
// was active.
func (c *Completions) HandleScrollbarDrag(y int) bool {
	if !c.scrollbarDragging {
		return false
	}
	geo := c.scrollbarGeometry()
	if !geo.Visible() {
		c.scrollbarDragging = false
		return true
	}
	target := geo.OffsetForThumbTop(y - c.scrollbarGrab)
	if delta := target - c.list.Offset(); delta != 0 {
		c.ScrollBy(delta)
	}
	return true
}

// HandleScrollbarRelease ends a captured scrollbar drag. It reports whether
// a drag was active.
func (c *Completions) HandleScrollbarRelease() bool {
	wasDragging := c.scrollbarDragging
	c.scrollbarDragging = false
	c.scrollbarGrab = 0
	return wasDragging
}

// ScrollBy moves the visible window by lines without moving the selected
// row, so the wheel cannot change what Enter inserts. lines follows the
// pointer direction: positive scrolls down. The list owns the reverse sign
// via [list.List.ScrollByViewport], so no compensation is needed here.
func (c *Completions) ScrollBy(lines int) {
	if !c.open || lines == 0 {
		return
	}
	c.list.ScrollByViewport(lines)
}

// SelectAt selects the row at viewport cell (x, y) without inserting it.
// Clicks only move the selection; Enter or Tab confirms.
func (c *Completions) SelectAt(x, y int) bool {
	if !c.open {
		return false
	}
	index, _ := c.list.ItemIndexAtPosition(x, y)
	if index < 0 {
		return false
	}
	c.list.SetSelected(index)
	c.list.ScrollToSelected()
	return true
}

func (c *Completions) updateSize() {
	c.resize(true)
}

// resize fits the popup to the active rows. When reset is true it selects the
// first row, matching query-entry behavior; view swaps pass false so the
// caller can restore the selected entry afterwards.
func (c *Completions) resize(reset bool) {
	items := c.filtered
	height := ordered.Clamp(len(items), int(minHeight), int(maxHeight))
	// Fit the height first so the visible range used for the width covers
	// all rows the popup will actually paint (e.g. after a view swap that
	// changed the row count).
	c.list.SetSize(c.list.Width(), height)
	start, end := c.list.VisibleItemIndices()
	width := 0
	for i := start; i <= end; i++ {
		item := c.list.ItemAt(i)
		if item == nil {
			continue
		}
		s := item.(interface{ Text() string }).Text()
		width = max(width, ansi.StringWidth(s))
	}
	c.width = ordered.Clamp(width+2, int(minWidth), int(maxWidth))
	c.height = height
	c.list.SetSize(c.width, c.height)
	if reset {
		c.list.SelectFirst()
		c.list.ScrollToSelected()
	}
	if !c.scrollbarGeometry().Visible() {
		c.scrollbarHovered = false
		c.scrollbarDragging = false
		c.scrollbarGrab = 0
	}
}

// HasItems returns whether there are visible items.
func (c *Completions) HasItems() bool {
	return len(c.filtered) > 0
}

// Update handles key events for the completions.
func (c *Completions) Update(msg tea.KeyPressMsg) (tea.Msg, bool) {
	if !c.open {
		return nil, false
	}

	switch {
	case key.Matches(msg, c.keyMap.Up):
		c.selectPrev()
		return nil, true

	case key.Matches(msg, c.keyMap.Down):
		c.selectNext()
		return nil, true

	case key.Matches(msg, c.keyMap.ToggleView):
		c.toggleView()
		return nil, true

	case key.Matches(msg, c.keyMap.Select):
		return c.selectCurrent(), true

	case key.Matches(msg, c.keyMap.Cancel):
		c.Close()
		return ClosedMsg{}, true
	}

	return nil, false
}

// selectPrev selects the previous item with circular navigation.
func (c *Completions) selectPrev() {
	items := c.filtered
	if len(items) == 0 {
		return
	}
	if !c.list.SelectPrev() {
		c.list.WrapToEnd()
	}
	c.list.ScrollToSelected()
}

// selectNext selects the next item with circular navigation.
func (c *Completions) selectNext() {
	items := c.filtered
	if len(items) == 0 {
		return
	}
	if !c.list.SelectNext() {
		c.list.WrapToStart()
	}
	c.list.ScrollToSelected()
}

// selectCurrent returns the completion for the selected item and closes the
// popup. Navigation keys only move the selection.
func (c *Completions) selectCurrent() tea.Msg {
	items := c.filtered
	if len(items) == 0 {
		return nil
	}

	selected := c.list.Selected()
	if selected < 0 || selected >= len(items) {
		return nil
	}

	item, ok := items[selected].(*CompletionItem)
	if !ok {
		return nil
	}

	c.open = false

	switch item := item.Value().(type) {
	case FileCompletionValue:
		return SelectionMsg[FileCompletionValue]{Value: item}
	default:
		return nil
	}
}

// Render renders the completions popup, including its interactive
// scrollbar when the list overflows.
func (c *Completions) Render() string {
	if !c.open {
		return ""
	}

	items := c.filtered
	if len(items) == 0 {
		return ""
	}

	view := c.list.List.Render()
	geo := c.scrollbarGeometry()
	if sb := common.ScrollbarGeometryRows(
		c.scrollbarStyleSet(),
		geo,
		common.ScrollbarStateFor(c.scrollbarHovered, c.scrollbarDragging),
	); sb != "" {
		return lipgloss.JoinHorizontal(lipgloss.Top, view, sb)
	}
	return view
}

// loadFiles lists the files under the working directory, with the open ones
// that are listed first, in the order given.
func loadFiles(depth, limit int, open []string) []FileCompletionValue {
	files, _, _ := fsext.ListDirectory(".", nil, depth, limit)
	slices.Sort(files)
	isDirs := make([]bool, len(files))
	for i, file := range files {
		isDirs[i] = strings.HasSuffix(file, "/") || strings.HasSuffix(file, string(filepath.Separator))
		files[i] = filepath.ToSlash(filepath.Clean(file))
	}
	listed := make(map[string]bool, len(files))
	for _, file := range files {
		listed[file] = true
	}
	result := make([]FileCompletionValue, 0, len(files))
	added := make(map[string]bool, len(open))
	for _, path := range open {
		rel := relativePath(path)
		if listed[rel] && !added[rel] {
			added[rel] = true
			result = append(result, FileCompletionValue{Path: rel})
		}
	}
	for i, file := range files {
		if !added[file] {
			result = append(result, FileCompletionValue{Path: file, IsDir: isDirs[i]})
		}
	}
	return result
}

// relativePath returns path relative to the working directory, with slashes,
// or "" when it is outside of it.
func relativePath(path string) string {
	if !filepath.IsAbs(path) {
		return filepath.ToSlash(filepath.Clean(path))
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}
