package dialog

import (
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
)

// ModelsID is the identifier for the model selection dialog.
const ModelsID = "models"

const (
	defaultModelsDialogMaxWidth = 73
	modelsInputPlaceholder      = "Choose a model"
	configOptionDialogPrefix    = "config-option:"
)

// ConfigOptionDialogID returns the dialog ID for one config option picker.
func ConfigOptionDialogID(optionID string) string {
	return configOptionDialogPrefix + optionID
}

// Models is a picker for one configuration option the agent advertised,
// normally the model. The option and its values belong to the session, so
// the dialog never consults the local provider catalog.
type Models struct {
	com         *common.Common
	option      workspace.ConfigOption
	id          string
	title       string
	placeholder string

	keyMap struct {
		UpDown   key.Binding
		Select   key.Binding
		Next     key.Binding
		Previous key.Binding
		Close    key.Binding
	}
	list      *ModelsList
	input     textinput.Model
	help      help.Model
	listArea  image.Rectangle
	scrollbar ListRegion

	lastClickTime time.Time
	lastClickID   string
}

var _ Dialog = (*Models)(nil)

// NewModels creates a picker for an agent-advertised configuration option.
func NewModels(com *common.Common, option workspace.ConfigOption) *Models {
	return newModels(com, option, ModelsID, "Switch Model", modelsInputPlaceholder)
}

// NewConfigOption creates a picker for any agent-advertised configuration
// option, such as reasoning effort. It has its own dialog ID so it cannot
// displace an open model picker.
func NewConfigOption(com *common.Common, option workspace.ConfigOption) *Models {
	title := "Switch " + option.Name
	placeholder := "Choose " + strings.ToLower(option.Name)
	return newModels(com, option, ConfigOptionDialogID(option.ID), title, placeholder)
}

func newModels(com *common.Common, option workspace.ConfigOption, id, title, placeholder string) *Models {
	t := com.Styles
	m := &Models{
		com:         com,
		option:      option,
		id:          id,
		title:       title,
		placeholder: placeholder,
	}

	help := help.New()
	help.Styles = t.DialogHelpStyles()
	m.help = help

	m.list = NewModelsList(t)
	m.list.Focus()
	m.list.SetSelected(0)

	m.input = textinput.New()
	m.input.SetVirtualCursor(false)
	m.input.Placeholder = m.placeholder
	m.input.SetStyles(com.Styles.TextInput)
	m.input.Focus()

	m.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "confirm"),
	)
	m.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	m.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	m.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	m.keyMap.Close = CloseKey

	m.setOptionItems()

	return m
}

// ID implements Dialog.
func (m *Models) ID() string {
	return m.id
}

// HandleMsg implements Dialog.
func (m *Models) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, m.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, m.keyMap.Previous):
			m.list.Focus()
			if m.list.IsSelectedFirst() {
				m.list.SelectLast()
			} else {
				m.list.SelectPrev()
			}
			m.list.ScrollToSelected()
		case key.Matches(msg, m.keyMap.Next):
			m.list.Focus()
			if m.list.IsSelectedLast() {
				m.list.SelectFirst()
			} else {
				m.list.SelectNext()
			}
			m.list.ScrollToSelected()
		case key.Matches(msg, m.keyMap.Select):
			item, ok := m.list.SelectedItem().(*ModelItem)
			if !ok || item == nil {
				break
			}
			return ActionSelectConfigOption{
				OptionID: item.optionID,
				Value:    item.Value(),
			}
		default:
			prevValue := m.input.Value()
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			value := m.input.Value()
			if value != prevValue {
				m.list.Focus()
				m.list.SetFilter(value)
				m.list.SelectFirst()
				m.list.ScrollToTop()
			}
			return ActionCmd{Cmd: cmd}
		}
	case common.CoalescedWheelMsg:
		if image.Pt(msg.Mouse.X, msg.Mouse.Y).In(m.listArea) {
			m.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.MouseMotionMsg:
		if !m.listArea.Empty() {
			m.scrollbar.HandleMotion(m.list.List, m.listArea, msg)
		}
	case tea.MouseReleaseMsg:
		m.scrollbar.HandleRelease()
	case tea.MouseClickMsg:
		if m.scrollbar.HandleClick(m.list.List, m.listArea, msg) {
			m.resetMouseClick()
			return nil
		}
		return m.handleMouseClick(msg)
	}
	return nil
}

// HandlesHover implements [HoverDialog].
func (m *Models) HandlesHover() bool {
	return hasHoverableItem(m.list.List)
}

// handleMouseClick selects a model item under the pointer and selects it
// for use on a quick second click, matching the sessions dialog behavior.
// Clicks on group headers, spacers, and the scrollbar column neither select
// nor reset the double-click state.
func (m *Models) handleMouseClick(msg tea.MouseClickMsg) Action {
	if msg.Button != tea.MouseLeft {
		m.resetMouseClick()
		return nil
	}
	area := m.listArea
	area.Max.X = min(area.Max.X, area.Min.X+m.list.Width())
	point := image.Pt(msg.X, msg.Y)
	if !point.In(area) {
		m.resetMouseClick()
		return nil
	}
	index, _ := m.list.ItemIndexAtPosition(point.X-area.Min.X, point.Y-area.Min.Y)
	if index < 0 {
		m.resetMouseClick()
		return nil
	}
	modelItem, ok := m.list.ItemAt(index).(*ModelItem)
	if !ok {
		m.resetMouseClick()
		return nil
	}
	m.list.Focus()
	m.list.List.SetSelected(index)
	m.list.ScrollToSelected()
	now := time.Now()
	if m.lastClickID == modelItem.ID() && now.Sub(m.lastClickTime) <= sessionDoubleClickThreshold {
		m.resetMouseClick()
		return ActionSelectConfigOption{
			OptionID: modelItem.optionID,
			Value:    modelItem.Value(),
		}
	}
	m.lastClickTime = now
	m.lastClickID = modelItem.ID()
	return nil
}

func (m *Models) resetMouseClick() {
	m.lastClickTime = time.Time{}
	m.lastClickID = ""
}

// Cursor returns the cursor for the dialog.
func (m *Models) Cursor() *tea.Cursor {
	return InputCursor(m.com.Styles, m.input.Cursor())
}

// Draw implements [Dialog].
func (m *Models) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := m.com.Styles
	width := max(0, min(defaultModelsDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(defaultDialogHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()
	m.input.SetWidth(dialogInputTextWidth(t, m.input, innerWidth))

	listHeight, listTotalHeight, _ := sizeDialogList(t, m.list, innerWidth, height)

	rc := NewRenderContext(t, width)
	rc.Title = m.title
	rc.TitleInfo = m.option.Name
	if m.option.Description != "" {
		rc.AddPart(t.Dialog.PrimaryText.Render(m.option.Description))
	}

	inputView := t.Dialog.InputPrompt.Render(m.input.View())
	rc.AddPart(inputView)

	listView := t.Dialog.List.Height(m.list.Height()).Render(m.list.Render())
	listView = m.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, m.list.Offset())
	rc.AddPart(listView)

	rc.Help = renderDialogHelp(t, &m.help, m, innerWidth)

	cur := m.Cursor()
	view := rc.Render()
	m.updateListArea(area, view, listView, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, listHeight)
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

func (m *Models) updateListArea(
	area uv.Rectangle,
	view string,
	bodyView string,
	helpView string,
	viewStyle lipgloss.Style,
	bodyStyle lipgloss.Style,
	bodyWidth int,
	bodyHeight int,
) {
	m.listArea = dialogListArea(area, view, bodyView, helpView, viewStyle, bodyStyle, bodyWidth, bodyHeight)
}

// ShortHelp returns the short help view.
func (m *Models) ShortHelp() []key.Binding {
	return []key.Binding{
		m.keyMap.UpDown,
		m.keyMap.Select,
		m.keyMap.Close,
	}
}

// FullHelp returns the full help view.
func (m *Models) FullHelp() [][]key.Binding {
	return [][]key.Binding{m.ShortHelp()}
}

// setOptionItems rebuilds the list from the advertised option. Grouped
// options keep the agent's group headings; ungrouped ones get a single
// heading named after the option.
func (m *Models) setOptionItems() {
	t := m.com.Styles
	groups := make([]ModelGroup, 0, len(m.option.Groups)+1)
	if len(m.option.Groups) > 0 {
		for _, advertised := range m.option.Groups {
			group := NewModelGroup(t, advertised.Name)
			for _, value := range advertised.Values {
				group.AppendItems(NewModelItem(t, m.option.ID, value, value.Value == m.option.Current))
			}
			if len(group.Items) > 0 {
				groups = append(groups, group)
			}
		}
	} else {
		group := NewModelGroup(t, m.option.Name)
		for _, value := range m.option.Values {
			group.AppendItems(NewModelItem(t, m.option.ID, value, value.Value == m.option.Current))
		}
		if len(group.Items) > 0 {
			groups = append(groups, group)
		}
	}

	m.list.SetGroups(groups...)
	m.selectInitialValue()
}

// selectInitialValue selects the agent's current value when it is still
// listed, otherwise the first one.
func (m *Models) selectInitialValue() {
	if m.option.Current != "" &&
		m.list.SetSelectedItem(optionKey(m.option.ID, m.option.Current)) {
		m.list.ScrollToSelected()
		return
	}
	m.list.SelectFirst()
	m.list.ScrollToTop()
}

// optionKey identifies one value of one configuration option.
func optionKey(optionID, valueID string) string {
	if optionID == "" || valueID == "" {
		return ""
	}
	return optionID + ":" + valueID
}
