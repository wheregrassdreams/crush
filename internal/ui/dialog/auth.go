package dialog

import (
	"cmp"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/workspace"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/sahilm/fuzzy"
)

const (
	// AuthID is the identifier for the agent authentication dialog.
	AuthID              = "auth"
	authDialogMaxWidth  = 60
	authDialogMinHeight = 8
	authDialogMaxHeight = 16
)

// Auth lists the authentication methods the agent advertised. Choosing one
// runs the whole flow agent-side: ACP has no progress, code entry or cancel.
type Auth struct {
	com     *common.Common
	methods []workspace.AuthMethod

	help  help.Model
	list  *list.FilterableList
	input textinput.Model

	keyMap struct {
		Select   key.Binding
		Next     key.Binding
		Previous key.Binding
		UpDown   key.Binding
		Close    key.Binding
	}
}

// AuthItem is one selectable authentication method.
type AuthItem struct {
	*list.Versioned
	method  workspace.AuthMethod
	title   string
	info    string
	t       *styles.Styles
	m       fuzzy.Match
	cache   map[int]string
	focused bool
}

var (
	_ Dialog   = (*Auth)(nil)
	_ ListItem = (*AuthItem)(nil)
)

// NewAuth creates a dialog for the methods the agent advertised. Terminal
// methods are listed as instructions because this frontend cannot relaunch
// the agent interactively.
func NewAuth(com *common.Common, methods []workspace.AuthMethod) *Auth {
	a := &Auth{com: com, methods: methods}

	help := help.New()
	help.Styles = com.Styles.DialogHelpStyles()
	a.help = help

	a.list = list.NewFilterableList()
	a.list.Focus()

	a.input = textinput.New()
	a.input.SetVirtualCursor(false)
	a.input.Placeholder = "Type to filter"
	a.input.SetStyles(com.Styles.TextInput)
	a.input.Focus()

	a.keyMap.Select = key.NewBinding(
		key.WithKeys("enter", "ctrl+y"),
		key.WithHelp("enter", "authenticate"),
	)
	a.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	a.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	a.keyMap.UpDown = key.NewBinding(
		key.WithKeys("up", "down"),
		key.WithHelp("↑/↓", "choose"),
	)
	a.keyMap.Close = CloseKey

	a.setItems()

	return a
}

// ID implements Dialog.
func (a *Auth) ID() string {
	return AuthID
}

// HandleMsg implements [Dialog].
func (a *Auth) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, a.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, a.keyMap.Previous):
			a.list.Focus()
			if a.list.IsSelectedFirst() {
				a.list.SelectLast()
				a.list.ScrollToBottom()
				break
			}
			a.list.SelectPrev()
			a.list.ScrollToSelected()
		case key.Matches(msg, a.keyMap.Next):
			a.list.Focus()
			if a.list.IsSelectedLast() {
				a.list.SelectFirst()
				a.list.ScrollToTop()
				break
			}
			a.list.SelectNext()
			a.list.ScrollToSelected()
		case key.Matches(msg, a.keyMap.Select):
			item, ok := a.list.SelectedItem().(*AuthItem)
			if !ok || item == nil {
				break
			}
			return ActionAuthenticate{MethodID: item.method.ID}
		default:
			prevValue := a.input.Value()
			var cmd tea.Cmd
			a.input, cmd = a.input.Update(msg)
			value := a.input.Value()
			if value != prevValue {
				a.list.SetFilter(value)
				a.list.ScrollToTop()
				a.list.SetSelected(0)
			}
			return ActionCmd{Cmd: cmd}
		}
	}
	return nil
}

// Cursor returns the cursor position relative to the dialog.
func (a *Auth) Cursor() *tea.Cursor {
	return InputCursor(a.com.Styles, a.input.Cursor())
}

// Draw implements [Dialog].
func (a *Auth) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := a.com.Styles
	width := max(0, min(authDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()

	a.input.SetWidth(dialogInputTextWidth(t, a.input, innerWidth))

	listTotalHeight := a.list.TotalHeight()
	heightOffset := t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight +
		t.Dialog.InputPrompt.GetVerticalFrameSize() + inputContentHeight +
		t.Dialog.HelpView.GetVerticalFrameSize() +
		t.Dialog.View.GetVerticalFrameSize()
	desiredHeight := heightOffset + listTotalHeight
	maxAvailable := area.Dy() - t.Dialog.View.GetVerticalBorderSize()
	height := max(authDialogMinHeight, min(authDialogMaxHeight, desiredHeight, maxAvailable))

	listHeight, listTotalHeight, _ := sizeDialogList(t, a.list, innerWidth, height)

	rc := NewRenderContext(t, width)
	rc.Title = "Authenticate"

	if len(a.list.FilteredItems()) > 0 {
		inputView := t.Dialog.InputPrompt.Render(a.input.View())
		rc.AddPart(inputView)

		visibleCount := len(a.list.FilteredItems())
		if a.list.Height() >= visibleCount {
			a.list.ScrollToTop()
		} else {
			a.list.ScrollToSelected()
		}

		listView := t.Dialog.List.Height(a.list.Height()).Render(a.list.Render())
		listView = joinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, a.list.Offset())
		rc.AddPart(listView)
	} else {
		rc.AddPart(t.Dialog.SecondaryText.Render("The agent needs you to sign in before it can run."))
	}

	if hint := a.terminalHint(t, innerWidth); hint != "" {
		rc.AddPart(hint)
	}

	rc.Help = renderDialogHelp(t, &a.help, a, innerWidth)

	view := rc.Render()

	cur := a.Cursor()
	if len(a.list.FilteredItems()) == 0 {
		cur = nil
	}
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// terminalHint explains the methods that must run outside the client.
func (a *Auth) terminalHint(t *styles.Styles, width int) string {
	var lines []string
	for _, method := range a.methods {
		if !method.Terminal {
			continue
		}
		description := cmp.Or(
			method.Description,
			fmt.Sprintf("run the agent's login command for %s in a terminal", strings.ToLower(method.Name)),
		)
		lines = append(lines, t.Dialog.SecondaryText.Render("• "+method.Name+": "+description))
	}
	if len(lines) == 0 {
		return ""
	}
	return lipglossJoin(lines, width)
}

// ShortHelp returns the short help view.
func (a *Auth) ShortHelp() []key.Binding {
	if len(a.list.FilteredItems()) == 0 {
		return []key.Binding{a.keyMap.Close}
	}
	return []key.Binding{
		a.keyMap.UpDown,
		a.keyMap.Select,
		a.keyMap.Close,
	}
}

// FullHelp returns the full help view.
func (a *Auth) FullHelp() [][]key.Binding {
	return [][]key.Binding{a.ShortHelp()}
}

// setItems loads the non-terminal methods into the list.
func (a *Auth) setItems() {
	items := make([]list.FilterableItem, 0, len(a.methods))
	selected := 0
	for _, method := range a.methods {
		if method.Terminal {
			continue
		}
		item := &AuthItem{
			Versioned: list.NewVersioned(),
			method:    method,
			title:     method.Name,
			info:      method.Description,
			t:         a.com.Styles,
			cache:     make(map[int]string),
		}
		items = append(items, item)
	}
	a.list.SetItems(items...)
	a.list.SetSelected(selected)
	a.list.ScrollToSelected()
}

// Filter returns the filter value for the auth item.
func (a *AuthItem) Filter() string {
	return a.title
}

// ID returns the unique identifier for the authentication method.
func (a *AuthItem) ID() string {
	return a.method.ID
}

// SetFocused sets the focus state of the auth item.
func (a *AuthItem) SetFocused(focused bool) {
	if a.focused == focused {
		return
	}
	a.cache = nil
	a.focused = focused
	if a.Versioned != nil {
		a.Bump()
	}
}

// SetMatch sets the fuzzy match for the auth item.
func (a *AuthItem) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(a.m, m) {
		return
	}
	a.cache = nil
	a.m = m
	if a.Versioned != nil {
		a.Bump()
	}
}

// Render returns the string representation of the auth item.
func (a *AuthItem) Render(width int) string {
	styles := ListItemStyles{
		ItemBlurred:     a.t.Dialog.NormalItem,
		ItemFocused:     a.t.Dialog.SelectedItem,
		InfoTextBlurred: a.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: a.t.Dialog.ListItem.InfoFocused,
	}
	return renderItem(styles, a.title, a.info, a.focused, false, width, a.cache, &a.m)
}

// lipglossJoin joins lines vertically at the given width.
func lipglossJoin(lines []string, width int) string {
	joined := strings.Join(lines, "\n")
	return lipgloss.NewStyle().Width(width).Render(joined)
}
