package dialog

import (
	"cmp"
	"fmt"
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/crush/internal/ui/util"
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

	// loading is true while the chosen method is running agent-side.
	loading     bool
	methodLabel string
	authErr     string
	notice      string
	spinner     spinner.Model
	// listArea is the list's screen rectangle, refreshed on every Draw so
	// pointer events can be mapped back to a row.
	listArea  image.Rectangle
	scrollbar ListRegion
	// backdrop publishes the painted frame for outside-click dismissal.
	backdrop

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
	hovered bool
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

	a.spinner = spinner.New()
	a.spinner.Spinner = spinner.Dot
	a.spinner.Style = com.Styles.Dialog.Spinner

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

var _ BackdropCloser = (*Auth)(nil)

// BeginAuth marks the dialog as authenticating with methodID and returns
// the spinner tick command.
func (a *Auth) BeginAuth(methodID string) tea.Cmd {
	a.loading = true
	a.authErr = ""
	a.methodLabel = methodID
	for _, method := range a.methods {
		if method.ID == methodID {
			a.methodLabel = method.Name
			if a.methodLabel == "" {
				a.methodLabel = methodID
			}
			break
		}
	}
	return a.spinner.Tick
}

// EndAuth clears the loading state after a successful authentication.
func (a *Auth) EndAuth() {
	a.loading = false
	a.authErr = ""
}

// SetAuthError leaves the dialog open with a visible failure message.
func (a *Auth) SetAuthError(err error) {
	a.loading = false
	if err == nil {
		a.authErr = ""
		return
	}
	a.authErr = util.SanitizeText(err.Error())
}

// SetNotice shows context above the methods, e.g. why auth was requested.
func (a *Auth) SetNotice(notice string) {
	a.notice = util.SanitizeText(notice)
}

// Loading reports whether an authentication call is in flight.
func (a *Auth) Loading() bool { return a.loading }

// Error returns the current visible authentication error.
func (a *Auth) Error() string { return a.authErr }

// HandleMsg implements [Dialog].
func (a *Auth) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if a.loading {
			var cmd tea.Cmd
			a.spinner, cmd = a.spinner.Update(msg)
			return ActionCmd{Cmd: cmd}
		}
	case tea.MouseMotionMsg:
		if a.loading {
			return nil
		}
		a.scrollbar.HandleMotion(a.list.List, a.listArea, msg)
	case tea.MouseReleaseMsg:
		a.scrollbar.HandleRelease()
	case tea.MouseClickMsg:
		if a.loading {
			if a.backdrop.clickedOutside(msg) {
				return ActionCancelAuth{}
			}
			return nil
		}
		if a.backdrop.clickedOutside(msg) {
			return ActionClose{}
		}
		if a.scrollbar.HandleClick(a.list.List, a.listArea, msg) {
			return nil
		}
		return clickListItem(a.list.List, a.listArea, msg, func(int) Action {
			return a.activateSelected()
		})
	case common.CoalescedWheelMsg:
		// The wheel scrolls rows without moving the selection: a wheel
		// tick must not change what Enter authenticates.
		if msg.DeltaY != 0 && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(a.listArea) {
			a.list.ScrollBy(common.WheelLines(msg.DeltaY))
		}
	case tea.KeyPressMsg:
		if a.loading {
			if key.Matches(msg, a.keyMap.Close) {
				return ActionCancelAuth{}
			}
			return nil
		}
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

// activateSelected starts the selected authentication method, the same
// action Enter performs. Clicks reuse it after selecting the clicked row.
func (a *Auth) activateSelected() Action {
	item, ok := a.list.SelectedItem().(*AuthItem)
	if !ok || item == nil {
		return nil
	}
	return ActionAuthenticate{MethodID: item.method.ID}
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

	if a.notice != "" {
		rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Render(a.notice))
	}

	var listView string
	if a.loading {
		label := a.methodLabel
		if label == "" {
			label = "the selected method"
		}
		rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Render("Signing in with " + label + "…"))
	} else if len(a.list.FilteredItems()) > 0 {
		inputView := t.Dialog.InputPrompt.Render(a.input.View())
		rc.AddPart(inputView)

		visibleCount := len(a.list.FilteredItems())
		if a.list.Height() >= visibleCount {
			a.list.ScrollToTop()
		}

		listView = t.Dialog.List.Height(a.list.Height()).Render(a.list.Render())
		listView = a.scrollbar.JoinScrollbar(t, listView, listHeight, listTotalHeight, listHeight, a.list.Offset())
		rc.AddPart(listView)
	} else {
		rc.AddPart(t.Dialog.SecondaryText.Render("The agent needs you to sign in before it can run."))
	}
	if a.authErr != "" {
		rc.AddPart(t.Status.ErrorMessage.Width(innerWidth).Render(a.authErr))
	}

	hint := a.terminalHint(t, innerWidth)
	if hint != "" {
		rc.AddPart(hint)
	}

	rc.Help = renderDialogHelp(t, &a.help, a, innerWidth)
	if a.loading {
		rc.Help = t.Dialog.HelpView.Width(innerWidth).Render(a.spinner.View() + " Authenticating… (esc cancel)")
	}

	view := rc.Render()
	a.backdrop.setFrame(area, view)

	if listView != "" {
		// The terminal hint follows the list, so include it in the measured
		// body to keep the list's hit area anchored to its rendered top.
		areaBody, bodyHeight := listView, a.list.Height()
		if hint != "" {
			areaBody = lipgloss.JoinVertical(lipgloss.Left, listView, hint)
			bodyHeight += lipgloss.Height(hint)
		}
		a.listArea = dialogListArea(area, view, areaBody, rc.Help, rc.ViewStyle, t.Dialog.List, innerWidth, bodyHeight)
	}

	cur := a.Cursor()
	if a.loading || len(a.list.FilteredItems()) == 0 {
		cur = nil
	}
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// HandlesHover implements [HoverDialog].
func (a *Auth) HandlesHover() bool {
	return hasHoverableItem(a.list.List)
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

// closeBinding adapts the Esc hint to what Esc does right now.
func (a *Auth) closeBinding() key.Binding {
	b := a.keyMap.Close
	if a.loading {
		b.SetHelp("esc", "cancel")
	} else {
		b.SetHelp("esc", "exit")
	}
	return b
}

// ShortHelp returns the short help view.
func (a *Auth) ShortHelp() []key.Binding {
	closeBinding := a.closeBinding()
	if a.loading || len(a.list.FilteredItems()) == 0 {
		return []key.Binding{closeBinding}
	}
	return []key.Binding{
		a.keyMap.UpDown,
		a.keyMap.Select,
		closeBinding,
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

// SetHovered implements [list.Hoverable].
func (a *AuthItem) SetHovered(hovered bool) {
	if a.hovered == hovered {
		return
	}
	a.cache = nil
	a.hovered = hovered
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
	hovered := a.hovered && !a.focused
	styles := ListItemStyles{
		ItemBlurred:     a.t.Dialog.NormalItem,
		ItemFocused:     a.t.Dialog.SelectedItem,
		ItemHovered:     a.t.Dialog.HoveredItem,
		InfoTextBlurred: a.t.Dialog.ListItem.InfoBlurred,
		InfoTextFocused: a.t.Dialog.ListItem.InfoFocused,
	}
	return renderItem(styles, a.title, a.info, a.focused, hovered, width, a.cache, &a.m)
}

// lipglossJoin joins lines vertically at the given width.
func lipglossJoin(lines []string, width int) string {
	joined := strings.Join(lines, "\n")
	return lipgloss.NewStyle().Width(width).Render(joined)
}
