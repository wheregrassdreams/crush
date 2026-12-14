package dialog

import (
	"fmt"
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
)

const (
	ThemeEditorID              = "theme_editor"
	themeEditorDialogMaxWidth  = 74
	themeEditorDialogMaxHeight = 24
)

type paletteSlot struct {
	name string
	get  func(styles.Palette) string
	set  func(*styles.Palette, string)
}

// ThemeEditor edits a theme palette with live preview. name is the theme
// being edited (the key under which it is stored); base is the built-in
// theme its palette is derived from.
type ThemeEditor struct {
	com     *common.Common
	help    help.Model
	input   textinput.Model
	name    string
	base    string
	palette styles.Palette
	slots   []paletteSlot
	index   int
	scroll  int
	invalid bool
	// wheelActive suppresses following the selection so a wheel scroll can
	// leave the selected slot off screen until the next key or click.
	wheelActive bool
	// backdrop publishes the painted frame for outside-click dismissal.
	backdrop
	// hoverSlot is the palette row under the pointer, -1 when none, and
	// listArea is the row area from the last Draw.
	hoverSlot int
	listArea  image.Rectangle

	keyMap struct {
		Save     key.Binding
		Next     key.Binding
		Previous key.Binding
		Close    key.Binding
	}
}

var (
	_ Dialog         = (*ThemeEditor)(nil)
	_ BackdropCloser = (*ThemeEditor)(nil)
)

// NewThemeEditor creates an editor for the given theme. When themeName is
// empty the currently active theme is edited.
func NewThemeEditor(com *common.Common, themeName string) *ThemeEditor {
	ed := &ThemeEditor{com: com, name: themeName, base: "charmtone-panther", slots: newPaletteSlots(), hoverSlot: -1}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	ed.help = h

	ed.input = textinput.New()
	ed.input.SetVirtualCursor(false)
	ed.input.SetStyles(com.Styles.TextInput)
	ed.input.Prompt = ""
	ed.input.Focus()

	ed.keyMap.Save = key.NewBinding(key.WithKeys("enter", "ctrl+s"), key.WithHelp("enter", "save"))
	ed.keyMap.Next = key.NewBinding(key.WithKeys("down", "ctrl+n", "tab"), key.WithHelp("↓", "next"))
	ed.keyMap.Previous = key.NewBinding(key.WithKeys("up", "ctrl+p", "shift+tab"), key.WithHelp("↑", "previous"))
	ed.keyMap.Close = CloseKey

	ed.loadTheme()
	ed.syncInput()
	return ed
}

func (ed *ThemeEditor) ID() string {
	return ThemeEditorID
}

func (ed *ThemeEditor) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.MouseMotionMsg:
		ed.hoverSlot = ed.slotAt(msg.X, msg.Y)
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return nil
		}
		if ed.backdrop.clickedOutside(msg) {
			return ActionRevertThemePalette{}
		}
		ed.wheelActive = false
		index := ed.slotAt(msg.X, msg.Y)
		if index < 0 {
			return nil
		}
		ed.applyInput()
		ed.index = index
		ed.syncInput()
		ed.keepSelectedVisible(0)
		return ActionPreviewThemePalette{Base: ed.base, Palette: ed.palette}
	case common.CoalescedWheelMsg:
		return ed.handleWheel(msg)
	case tea.KeyPressMsg:
		ed.wheelActive = false
		switch {
		case key.Matches(msg, ed.keyMap.Close):
			return ActionRevertThemePalette{}
		case key.Matches(msg, ed.keyMap.Save):
			ed.applyInput()
			if ed.invalid {
				return nil
			}
			return ActionSaveThemePalette{Name: ed.name, Base: ed.base, Palette: ed.palette}
		case key.Matches(msg, ed.keyMap.Previous):
			ed.applyInput()
			if ed.index == 0 {
				ed.index = len(ed.slots) - 1
			} else {
				ed.index--
			}
			ed.syncInput()
			ed.keepSelectedVisible(0)
			return ActionPreviewThemePalette{Base: ed.base, Palette: ed.palette}
		case key.Matches(msg, ed.keyMap.Next):
			ed.applyInput()
			ed.index = (ed.index + 1) % len(ed.slots)
			ed.syncInput()
			ed.keepSelectedVisible(0)
			return ActionPreviewThemePalette{Base: ed.base, Palette: ed.palette}
		default:
			ed.input, _ = ed.input.Update(msg)
			ed.applyInput()
			return ActionPreviewThemePalette{Base: ed.base, Palette: ed.palette}
		}
	}
	return nil
}

// slotAt maps a screen cell to a palette row, or -1 outside the list.
func (ed *ThemeEditor) slotAt(x, y int) int {
	if ed.listArea.Empty() || x < ed.listArea.Min.X || x >= ed.listArea.Max.X || y < ed.listArea.Min.Y || y >= ed.listArea.Max.Y {
		return -1
	}
	index := ed.scroll + (y - ed.listArea.Min.Y)
	if index < 0 || index >= len(ed.slots) {
		return -1
	}
	return index
}

// handleWheel scrolls the slot window without moving the selected slot: a
// wheel tick must not change which slot the input edits.
func (ed *ThemeEditor) handleWheel(msg common.CoalescedWheelMsg) Action {
	if msg.DeltaY == 0 || len(ed.slots) == 0 || ed.listArea.Empty() {
		return nil
	}
	height := ed.listArea.Dy()
	ed.wheelActive = true
	ed.scroll = max(0, min(ed.scroll+common.WheelLines(msg.DeltaY), len(ed.slots)-height))
	ed.hoverSlot = ed.slotAt(msg.Mouse.X, msg.Mouse.Y)
	return nil
}

// HandlesHover implements [HoverDialog].
func (ed *ThemeEditor) HandlesHover() bool {
	return len(ed.slots) > 0
}

func (ed *ThemeEditor) Cursor() *tea.Cursor {
	return ed.input.Cursor()
}

func (ed *ThemeEditor) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := ed.com.Styles
	width := max(0, min(themeEditorDialogMaxWidth, area.Dx()))
	height := max(0, min(themeEditorDialogMaxHeight, area.Dy()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()
	heightOffset := t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight +
		t.Dialog.HelpView.GetVerticalFrameSize() +
		t.Dialog.View.GetVerticalFrameSize()
	listHeight := max(1, height-heightOffset)
	if ed.wheelActive {
		ed.clampScroll(listHeight)
	} else {
		ed.keepSelectedVisible(listHeight)
	}

	listWidth := max(0, innerWidth-3) // Reserve space for scrollbar.
	// Compute label prefix width: 22-char name + space + swatch + space
	labelPrefix := fmt.Sprintf("%-22s %s ", "", styles.ColorSwatchIcon)
	inputPrefixWidth := lipgloss.Width(labelPrefix)
	inputWidth := listWidth - t.Dialog.NormalItem.GetPaddingLeft() - t.Dialog.NormalItem.GetPaddingRight() - inputPrefixWidth
	ed.input.SetWidth(max(0, inputWidth))
	ed.help.SetWidth(innerWidth)

	rc := NewRenderContext(t, width)
	rc.Title = fmt.Sprintf("Edit Theme: %s", ed.name)
	rc.Gap = 1
	listView := t.Dialog.List.MarginBottom(0).Height(listHeight).Render(ed.renderSlots(listWidth, listHeight))
	scrollbar := common.Scrollbar(t, listHeight, len(ed.slots), listHeight, ed.scroll)
	if scrollbar != "" {
		listView = lipgloss.JoinHorizontal(lipgloss.Top, listView, scrollbar)
	}
	rc.AddPart(listView)
	rc.Help = ed.help.View(ed)

	view := rc.Render()
	ed.backdrop.setFrame(area, view)

	ed.listArea = dialogListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, listWidth, listHeight)

	// Position cursor at the inline input within the selected slot, unless
	// the wheel has scrolled that slot out of view.
	cur := ed.Cursor()
	if cur != nil && ed.index >= ed.scroll && ed.index < ed.scroll+listHeight {
		selectedRow := ed.index - ed.scroll
		cur.Y += t.Dialog.View.GetBorderTopSize() +
			t.Dialog.View.GetPaddingTop() +
			t.Dialog.View.GetMarginTop() +
			titleContentHeight +
			rc.Gap +
			t.Dialog.List.GetBorderTopSize() +
			t.Dialog.List.GetPaddingTop() +
			t.Dialog.List.GetMarginTop() +
			selectedRow
		cur.X += t.Dialog.View.GetBorderLeftSize() +
			t.Dialog.View.GetPaddingLeft() +
			t.Dialog.View.GetMarginLeft() +
			t.Dialog.List.GetBorderLeftSize() +
			t.Dialog.List.GetPaddingLeft() +
			t.Dialog.List.GetMarginLeft() +
			t.Dialog.NormalItem.GetBorderLeftSize() +
			t.Dialog.NormalItem.GetPaddingLeft() +
			t.Dialog.NormalItem.GetMarginLeft() +
			inputPrefixWidth
	} else if cur != nil {
		cur = nil
	}

	DrawCenterCursor(scr, area, view, cur)
	return cur
}

func (ed *ThemeEditor) ShortHelp() []key.Binding {
	return []key.Binding{ed.keyMap.Previous, ed.keyMap.Next, ed.keyMap.Save, ed.keyMap.Close}
}

func (ed *ThemeEditor) FullHelp() [][]key.Binding {
	return [][]key.Binding{{ed.keyMap.Previous, ed.keyMap.Next, ed.keyMap.Save, ed.keyMap.Close}}
}

func (ed *ThemeEditor) loadTheme() {
	cfg := ed.com.Config()
	if cfg == nil || cfg.Options == nil || cfg.Options.TUI == nil {
		if ed.name == "" {
			ed.name = "charmtone-panther"
		}
		ed.loadBuiltin(ed.name)
		return
	}
	// Fall back to the active theme when no specific theme was requested.
	if ed.name == "" {
		ed.name = cfg.Options.TUI.ActiveTheme
	}
	if ed.name == "" {
		ed.name = "charmtone-panther"
	}

	// Check for a user theme file first.
	if path, err := styles.FindThemeFile(ed.name); err == nil {
		if tf, terr := styles.LoadThemeFile(path); terr == nil {
			base := tf.Base
			if base == "" {
				base = "charmtone-panther"
			}
			merged, merr := styles.MergePalette(base, tf.Palette)
			if merr == nil {
				ed.base = base
				ed.palette = merged
				return
			}
		}
	}

	ed.loadBuiltin(ed.name)
}

func (ed *ThemeEditor) loadBuiltin(name string) {
	p, err := styles.ThemePalette(name)
	if err != nil {
		name = "charmtone-panther"
		p, _ = styles.ThemePalette(name)
	}
	ed.base = name
	ed.palette = p
}

func (ed *ThemeEditor) selectedSlot() paletteSlot {
	return ed.slots[ed.index]
}

func (ed *ThemeEditor) applyInput() {
	raw := strings.TrimSpace(ed.input.Value())
	if raw == "" {
		ed.invalid = false
		return
	}
	resolved := styles.ParseColor(raw)
	if resolved == "" {
		// Keep the existing color but flag the input so the user gets
		// feedback instead of the value being silently dropped.
		ed.invalid = true
		return
	}
	ed.invalid = false
	ed.selectedSlot().set(&ed.palette, resolved)
}

func (ed *ThemeEditor) syncInput() {
	ed.invalid = false
	ed.input.SetValue(ed.selectedSlot().get(ed.palette))
	ed.input.CursorEnd()
}

// clampScroll keeps the viewport within the slot list without following the
// selection, so a wheel scroll can leave the selected slot off screen until
// the next key or click.
func (ed *ThemeEditor) clampScroll(height int) {
	if height <= 0 {
		height = themeEditorDialogMaxHeight
	}
	ed.scroll = max(0, min(ed.scroll, len(ed.slots)-height))
}

func (ed *ThemeEditor) keepSelectedVisible(height int) {
	if height <= 0 {
		height = themeEditorDialogMaxHeight
	}
	if ed.index < ed.scroll {
		ed.scroll = ed.index
	}
	if ed.index >= ed.scroll+height {
		ed.scroll = ed.index - height + 1
	}
	// A taller window must not stay scrolled past the last slot.
	ed.scroll = max(0, min(ed.scroll, len(ed.slots)-height))
}

func (ed *ThemeEditor) renderSlots(width, height int) string {
	end := min(len(ed.slots), ed.scroll+height)
	lines := make([]string, 0, end-ed.scroll)
	for i := ed.scroll; i < end; i++ {
		slot := ed.slots[i]
		selected := i == ed.index

		var swatch string
		{
			value := slot.get(ed.palette)
			colorStr := styles.ColorString(value)
			swatchColor := colorStr
			if selected && ed.invalid {
				// Signal that the typed value is not a valid color and
				// will not be applied, rather than dropping it silently.
				swatchColor = styles.ColorString(ed.palette.Error)
			}
			swatch = lipgloss.NewStyle().Foreground(lipgloss.Color(swatchColor)).Render(styles.ColorSwatchIcon)
		}

		var line string
		rowStyle := ed.com.Styles.Dialog.NormalItem
		switch {
		case selected:
			// Render input inline at the value position.
			label := fmt.Sprintf("%-22s %s ", slot.name, swatch)
			line = rowStyle.Width(width).Render(label + ed.input.View())
		default:
			if i == ed.hoverSlot {
				rowStyle = ed.com.Styles.Dialog.HoveredItem
			}
			value := slot.get(ed.palette)
			label := fmt.Sprintf("%-22s %s %s", slot.name, swatch, value)
			line = rowStyle.Width(width).Render(label)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func newPaletteSlots() []paletteSlot {
	fields := styles.PaletteFields()
	slots := make([]paletteSlot, len(fields))
	for i, f := range fields {
		slots[i] = paletteSlot{name: f.Name, get: f.Get, set: f.Set}
	}
	return slots
}

var _ help.KeyMap = (*ThemeEditor)(nil)
