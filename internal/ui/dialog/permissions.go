package dialog

import (
	"encoding/json"
	"fmt"
	"image"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/diff"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/stringext"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// PermissionsID is the identifier for the permissions dialog.
const PermissionsID = "permissions"

// PermissionAction represents the user's response to a permission request.
type PermissionAction string

const (
	PermissionAllow           PermissionAction = "allow"
	PermissionAllowForSession PermissionAction = "allow_session"
	PermissionDeny            PermissionAction = "deny"
)

// Permissions dialog sizing constants.
const (
	// diffMaxWidth is the maximum width for diff views.
	diffMaxWidth = 180
	// diffSizeRatio is the size ratio for diff views relative to window.
	diffSizeRatio = 0.8
	// simpleMaxWidth is the maximum width for simple content dialogs.
	simpleMaxWidth = 100
	// simpleSizeRatio is the size ratio for simple content dialogs.
	simpleSizeRatio = 0.6
	// simpleHeightRatio is the height ratio for simple content dialogs.
	simpleHeightRatio = 0.5
	// splitModeMinWidth is the minimum width to enable split diff mode.
	splitModeMinWidth = 140
	// layoutSpacingLines is the number of empty lines used for layout spacing.
	layoutSpacingLines = 4
	// minWindowWidth is the minimum window width before forcing fullscreen.
	minWindowWidth = 77
	// minWindowHeight is the minimum window height before forcing fullscreen.
	minWindowHeight = 20
	// maxVisibleFileRows caps the file navigator so a request touching many
	// files cannot crowd out the diff itself.
	maxVisibleFileRows = 6
)

// Permissions represents a dialog for permission requests.
type Permissions struct {
	com          *common.Common
	windowWidth  int // Terminal window dimensions.
	windowHeight int
	fullscreen   bool // true when dialog is fullscreen

	permission permission.PermissionRequest
	// options are the buttons shown for this request: the agent's own
	// options when it advertised any, otherwise the built-in allow/deny
	// fallback. The slice index is what selectedOption holds.
	options        []permissionOption
	selectedOption int
	// hoverButton is the button under the pointer (-1 when none). It never
	// changes selectedOption, so the keyboard cursor stays where it was.
	hoverButton int
	buttonRects []image.Rectangle

	// files are the diffs in the agent's tool-call content, in its order.
	// selectedFile is the one whose diff the viewport shows.
	files        []diffFile
	selectedFile int
	fileRects    []fileHit
	// lastViewHeight is the rendered dialog height at the previous Draw,
	// used to drop a stale hover when the layout changes.
	lastViewHeight int

	viewport      viewport.Model
	viewportDirty bool // true when viewport content needs to be re-rendered
	viewportWidth int

	// Diff view state.
	diffSplitMode        *bool // nil means use default based on width
	defaultDiffSplitMode bool  // default split mode based on width
	diffXOffset          int   // horizontal scroll offset for diff view
	unifiedDiffContent   string
	splitDiffContent     string

	help   help.Model
	keyMap permissionsKeyMap
}

type permissionsKeyMap struct {
	Left             key.Binding
	Right            key.Binding
	Tab              key.Binding
	Select           key.Binding
	Allow            key.Binding
	AllowSession     key.Binding
	Deny             key.Binding
	Close            key.Binding
	ToggleDiffMode   key.Binding
	ToggleFullscreen key.Binding
	ScrollUp         key.Binding
	ScrollDown       key.Binding
	ScrollLeft       key.Binding
	ScrollRight      key.Binding
	NextFile         key.Binding
	PrevFile         key.Binding
	Choose           key.Binding
	Scroll           key.Binding
}

func defaultPermissionsKeyMap() permissionsKeyMap {
	return permissionsKeyMap{
		Left: key.NewBinding(
			key.WithKeys("left", "h"),
			key.WithHelp("←", "previous"),
		),
		Right: key.NewBinding(
			key.WithKeys("right", "l"),
			key.WithHelp("→", "next"),
		),
		Tab: key.NewBinding(
			key.WithKeys("tab"),
			key.WithHelp("tab", "next option"),
		),
		Select: key.NewBinding(
			// Approval stays on enter only: ctrl+y is a fast select in the
			// other dialogs, and a slip here approves a tool the user has
			// not read.
			key.WithKeys("enter"),
			key.WithHelp("enter", "confirm"),
		),
		Allow: key.NewBinding(
			key.WithKeys("a", "A", "ctrl+a"),
			key.WithHelp("a", "allow"),
		),
		AllowSession: key.NewBinding(
			key.WithKeys("s", "S", "ctrl+s"),
			key.WithHelp("s", "allow session"),
		),
		Deny: key.NewBinding(
			key.WithKeys("d", "D"),
			key.WithHelp("d", "deny"),
		),
		Close: key.NewBinding(
			key.WithKeys("esc", "alt+esc"),
			key.WithHelp("esc", "deny"),
		),
		ToggleDiffMode: key.NewBinding(
			key.WithKeys("t"),
			key.WithHelp("t", "toggle diff view"),
		),
		ToggleFullscreen: key.NewBinding(
			key.WithKeys("f"),
			key.WithHelp("f", "toggle fullscreen"),
		),
		ScrollUp: key.NewBinding(
			key.WithKeys("shift+up", "K"),
			key.WithHelp("shift+↑", "scroll up"),
		),
		ScrollDown: key.NewBinding(
			key.WithKeys("shift+down", "J"),
			key.WithHelp("shift+↓", "scroll down"),
		),
		ScrollLeft: key.NewBinding(
			key.WithKeys("shift+left", "H"),
			key.WithHelp("shift+←", "scroll left"),
		),
		ScrollRight: key.NewBinding(
			key.WithKeys("shift+right", "L"),
			key.WithHelp("shift+→", "scroll right"),
		),
		NextFile: key.NewBinding(
			key.WithKeys("down"),
			key.WithHelp("↓", "next file"),
		),
		PrevFile: key.NewBinding(
			key.WithKeys("up"),
			key.WithHelp("↑", "previous file"),
		),
		Choose: key.NewBinding(
			key.WithKeys("left", "right"),
			key.WithHelp("←/→", "choose"),
		),
		Scroll: key.NewBinding(
			key.WithKeys("shift+left", "shift+down", "shift+up", "shift+right"),
			key.WithHelp("shift+←↓↑→", "scroll"),
		),
	}
}

// permissionOption describes one button in the dialog. The slice index is
// what selectedOption holds, so the buttons, the keyboard cursor, and the
// action they resolve to cannot drift apart.
type permissionOption struct {
	text           string
	underlineIndex int
	action         PermissionAction
	// optionID is the agent's exact option ID to put on the wire. It is
	// empty for the built-in fallback buttons.
	optionID string
}

// permissionOptions are the fallback buttons shown when the agent
// advertises no options of its own.
var permissionOptions = []permissionOption{
	{"Allow", 0, PermissionAllow, ""},
	{"Allow for Session", 10, PermissionAllowForSession, ""},
	{"Deny", 0, PermissionDeny, ""},
}

// permissionOptionsFor returns the buttons to display. Agent-advertised
// options win, preserving the agent's order and labels; otherwise the
// built-in three-button fallback is used.
func permissionOptionsFor(perm permission.PermissionRequest) []permissionOption {
	if len(perm.Options) == 0 {
		return permissionOptions
	}
	options := make([]permissionOption, len(perm.Options))
	for i, opt := range perm.Options {
		text := strings.TrimSpace(opt.Name)
		if text == "" {
			text = string(opt.Kind)
		}
		if text == "" {
			text = fmt.Sprintf("Option %d", i+1)
		}
		underline := -1
		if text != "" {
			underline = 0
		}
		options[i] = permissionOption{
			text:           text,
			underlineIndex: underline,
			action:         optionAction(opt),
			optionID:       opt.ID,
		}
	}
	return options
}

// optionAction maps an agent option to the semantic action used for
// keyboard shortcuts, danger styling and the starting selection.
func optionAction(opt permission.PermissionOption) PermissionAction {
	switch opt.Kind {
	case permission.OptionKindAllowOnce:
		return PermissionAllow
	case permission.OptionKindAllowAlways:
		return PermissionAllowForSession
	case permission.OptionKindRejectOnce, permission.OptionKindRejectAlways:
		return PermissionDeny
	}
	text := strings.ToLower(string(opt.Kind) + " " + opt.Name)
	switch {
	case strings.Contains(text, "always") && strings.Contains(text, "allow"):
		return PermissionAllowForSession
	case strings.Contains(text, "allow") || strings.Contains(text, "approve"):
		return PermissionAllow
	default:
		// An unknown option must not look or start as an approval.
		return PermissionDeny
	}
}

// optionsList returns the buttons for this request. It guards against a
// zero-value dialog that never ran [NewPermissions].
func (p *Permissions) optionsList() []permissionOption {
	if len(p.options) > 0 {
		return p.options
	}
	return permissionOptions
}

// optionIndex returns the position of the built-in button that resolves to
// action.
func optionIndex(action PermissionAction) int {
	for i, o := range permissionOptions {
		if o.action == action {
			return i
		}
	}
	return 0
}

// defaultSelectedOption picks the button the cursor starts on. A flagged
// request starts on Deny so that answering the prompt by reflex refuses
// instead of approving.
func defaultSelectedOption(perm permission.PermissionRequest) int {
	options := permissionOptionsFor(perm)
	action := PermissionAllow
	if perm.Danger != "" {
		action = PermissionDeny
	}
	for i, opt := range options {
		if opt.action == action {
			return i
		}
	}
	return 0
}

// diffFile is one file diff from the agent's tool-call content, with the
// change counts shown in the file navigator.
type diffFile struct {
	path      string
	oldText   string
	newText   string
	additions int
	removals  int
}

// fileHit is one clickable row of the file navigator.
type fileHit struct {
	index int
	rect  image.Rectangle
}

// diffFilesFor collects the file diffs in the agent's tool-call content,
// preserving the agent's order.
func diffFilesFor(perm permission.PermissionRequest) []diffFile {
	if perm.ToolCall == nil {
		return nil
	}
	var files []diffFile
	for _, content := range perm.ToolCall.Content {
		if content.Type != permission.ToolCallContentDiff || content.Diff == nil {
			continue
		}
		_, additions, removals := diff.GenerateDiff(
			content.Diff.OldText, content.Diff.NewText, content.Diff.Path,
		)
		files = append(files, diffFile{
			path:      content.Diff.Path,
			oldText:   content.Diff.OldText,
			newText:   content.Diff.NewText,
			additions: additions,
			removals:  removals,
		})
	}
	return files
}

var _ Dialog = (*Permissions)(nil)

// PermissionsOption configures the permissions dialog.
type PermissionsOption func(*Permissions)

// WithDiffMode sets the initial diff mode (split or unified).
func WithDiffMode(split bool) PermissionsOption {
	return func(p *Permissions) {
		p.diffSplitMode = &split
	}
}

// NewPermissions creates a new permissions dialog.
func NewPermissions(com *common.Common, perm permission.PermissionRequest, opts ...PermissionsOption) *Permissions {
	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()

	km := defaultPermissionsKeyMap()

	// Configure viewport with matching keybindings.
	vp := viewport.New()
	vp.KeyMap = viewport.KeyMap{
		Up:    km.ScrollUp,
		Down:  km.ScrollDown,
		Left:  km.ScrollLeft,
		Right: km.ScrollRight,
		// Disable other viewport keys to avoid conflicts with dialog shortcuts.
		PageUp:       key.NewBinding(key.WithDisabled()),
		PageDown:     key.NewBinding(key.WithDisabled()),
		HalfPageUp:   key.NewBinding(key.WithDisabled()),
		HalfPageDown: key.NewBinding(key.WithDisabled()),
	}

	p := &Permissions{
		com:            com,
		permission:     perm,
		options:        permissionOptionsFor(perm),
		selectedOption: defaultSelectedOption(perm),
		hoverButton:    -1,
		files:          diffFilesFor(perm),
		viewport:       vp,
		help:           h,
		keyMap:         km,
	}

	for _, opt := range opts {
		opt(p)
	}

	return p
}

// Calculate usable content width (dialog border + horizontal padding).
func (p *Permissions) calculateContentWidth(width int) int {
	t := p.com.Styles
	const dialogHorizontalPadding = 2
	return width - t.Dialog.View.GetHorizontalFrameSize() - dialogHorizontalPadding
}

// ID implements [Dialog].
func (*Permissions) ID() string {
	return PermissionsID
}

// ToolCallID returns the tool call ID associated with this dialog's
// permission request.
func (p *Permissions) ToolCallID() string {
	return p.permission.ToolCallID
}

// RequestID returns the ID of the permission request this dialog answers.
func (p *Permissions) RequestID() string {
	return p.permission.ID
}

// ToolName returns the name of the tool this dialog is asking about.
func (p *Permissions) ToolName() string {
	return p.permission.ToolName
}

// ApprovalID returns the sideband approval audit id, when metadata supplied
// one. It is presentation metadata only.
func (p *Permissions) ApprovalID() string {
	return p.permission.ApprovalID
}

// ApplyApprovalMetadata enriches the dialog with sideband approval metadata
// when it matches this request by call id or approval id. It changes only
// presentation fields and never resolves the request.
func (p *Permissions) ApplyApprovalMetadata(meta permission.ApprovalMetadata) bool {
	if p == nil {
		return false
	}
	if !meta.MatchesApproval(p.permission.ToolCallID, p.permission.ApprovalID) &&
		!meta.MatchesApproval(p.permission.ID, p.permission.ApprovalID) {
		return false
	}
	if !permission.ApplyApprovalMetadata(&p.permission, meta) {
		return false
	}
	p.viewportDirty = true
	return true
}

// HandleMsg implements [Dialog].
func (p *Permissions) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, p.keyMap.Close):
			// Escape denies the permission request.
			return p.respondOrFallback(PermissionDeny)
		case key.Matches(msg, p.keyMap.Right), key.Matches(msg, p.keyMap.Tab):
			options := p.optionsList()
			p.selectedOption = (p.selectedOption + 1) % len(options)
		case key.Matches(msg, p.keyMap.Left):
			// Step forward by one short of a full cycle to avoid negative
			// modulo.
			options := p.optionsList()
			p.selectedOption = (p.selectedOption + len(options) - 1) % len(options)
		case key.Matches(msg, p.keyMap.NextFile):
			if !p.selectFile(p.selectedFile + 1) {
				p.viewport, _ = p.viewport.Update(msg)
			}
		case key.Matches(msg, p.keyMap.PrevFile):
			if !p.selectFile(p.selectedFile - 1) {
				p.viewport, _ = p.viewport.Update(msg)
			}
		case key.Matches(msg, p.keyMap.Select):
			return p.selectCurrentOption()
		case key.Matches(msg, p.keyMap.Allow):
			return p.respondAction(PermissionAllow)
		case key.Matches(msg, p.keyMap.AllowSession):
			return p.respondAction(PermissionAllowForSession)
		case key.Matches(msg, p.keyMap.Deny):
			return p.respondOrFallback(PermissionDeny)
		case key.Matches(msg, p.keyMap.ToggleDiffMode):
			if p.hasDiffView() {
				newMode := !p.isSplitMode()
				p.diffSplitMode = &newMode
				p.viewportDirty = true
			}
		case key.Matches(msg, p.keyMap.ToggleFullscreen):
			if p.hasDiffView() {
				p.fullscreen = !p.fullscreen
			}
		case key.Matches(msg, p.keyMap.ScrollDown):
			p.viewport, _ = p.viewport.Update(msg)
		case key.Matches(msg, p.keyMap.ScrollUp):
			p.viewport, _ = p.viewport.Update(msg)
		case key.Matches(msg, p.keyMap.ScrollLeft):
			if p.hasDiffView() {
				p.scrollLeft()
			} else {
				p.viewport, _ = p.viewport.Update(msg)
			}
		case key.Matches(msg, p.keyMap.ScrollRight):
			if p.hasDiffView() {
				p.scrollRight()
			} else {
				p.viewport, _ = p.viewport.Update(msg)
			}
		}
	case tea.MouseMotionMsg:
		p.hoverButton = p.buttonAt(msg.X, msg.Y)
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft {
			if index, ok := p.fileAt(msg.X, msg.Y); ok {
				p.selectFile(index)
				return nil
			}
			if index := p.buttonAt(msg.X, msg.Y); index >= 0 {
				return p.respondOption(p.optionsList()[index])
			}
		}
	case common.CoalescedWheelMsg:
		// Vertical scrolling is line-based, so it scales the coalesced
		// delta like the lists elsewhere. Horizontal diff scrolling is a
		// step, not a line count, so it keeps one step per event.
		if p.hasDiffView() {
			if msg.DeltaX < 0 {
				p.scrollLeft()
			} else if msg.DeltaX > 0 {
				p.scrollRight()
			} else {
				p.viewport.SetYOffset(p.viewport.YOffset() + common.WheelLines(msg.DeltaY))
			}
		} else if msg.DeltaX != 0 {
			p.viewport, _ = p.viewport.Update(tea.MouseWheelMsg(msg.Mouse))
		} else {
			p.viewport.SetYOffset(p.viewport.YOffset() + common.WheelLines(msg.DeltaY))
		}
	default:
		// Pass unhandled keys to viewport for non-diff content scrolling.
		if !p.hasDiffView() {
			p.viewport, _ = p.viewport.Update(msg)
			p.viewportDirty = true
		}
	}

	return nil
}

func (p *Permissions) selectCurrentOption() tea.Msg {
	options := p.optionsList()
	if p.selectedOption < 0 || p.selectedOption >= len(options) {
		// Only reachable through a bug, and refusing is the safe way to
		// be wrong.
		return p.respondOrFallback(PermissionDeny)
	}
	return p.respondOption(options[p.selectedOption])
}

func (p *Permissions) respond(action PermissionAction) tea.Msg {
	return ActionPermissionResponse{
		Permission: p.permission,
		Action:     action,
	}
}

// respondOption answers with one specific button, carrying the agent's
// option ID when there is one.
func (p *Permissions) respondOption(option permissionOption) tea.Msg {
	return ActionPermissionResponse{
		Permission: p.permission,
		Action:     option.action,
		OptionID:   option.optionID,
	}
}

// respondAction answers with the first displayed option that has the given
// semantic action, or nil when the agent offered no such option.
func (p *Permissions) respondAction(action PermissionAction) tea.Msg {
	for _, option := range p.optionsList() {
		if option.action == action {
			return p.respondOption(option)
		}
	}
	return nil
}

// respondOrFallback answers with a matching displayed option, falling back
// to a binary decision when the agent did not advertise one. Escape and
// deny use it so the dialog can always be dismissed.
func (p *Permissions) respondOrFallback(action PermissionAction) tea.Msg {
	if msg := p.respondAction(action); msg != nil {
		return msg
	}
	return p.respond(action)
}

func (p *Permissions) hasDiffView() bool {
	if len(p.files) > 0 {
		return true
	}
	switch p.permission.ToolName {
	case tools.EditToolName, tools.WriteToolName, tools.MultiEditToolName:
		return true
	}
	return false
}

// hasToolCallContent reports whether the agent sent content worth showing
// before approval.
func (p *Permissions) hasToolCallContent() bool {
	return p.permission.ToolCall != nil && len(p.permission.ToolCall.Content) > 0
}

// selectFile moves the diff viewport to another file, wrapping around.
// It reports whether the selection changed; a single-file request has
// nowhere to go.
func (p *Permissions) selectFile(index int) bool {
	if len(p.files) < 2 {
		return false
	}
	index = ((index % len(p.files)) + len(p.files)) % len(p.files)
	if index == p.selectedFile {
		return false
	}
	p.selectedFile = index
	p.diffXOffset = 0
	p.unifiedDiffContent = ""
	p.splitDiffContent = ""
	p.viewportDirty = true
	p.viewport.SetYOffset(0)
	return true
}

// fileAt returns the file index under the given screen cell, using the
// rectangles recorded by the last Draw.
func (p *Permissions) fileAt(x, y int) (int, bool) {
	point := image.Pt(x, y)
	for _, hit := range p.fileRects {
		if point.In(hit.rect) {
			return hit.index, true
		}
	}
	return 0, false
}

func (p *Permissions) isSplitMode() bool {
	if p.diffSplitMode != nil {
		return *p.diffSplitMode
	}
	return p.defaultDiffSplitMode
}

const horizontalScrollStep = 5

func (p *Permissions) scrollLeft() {
	p.diffXOffset = max(0, p.diffXOffset-horizontalScrollStep)
	p.viewportDirty = true
}

func (p *Permissions) scrollRight() {
	p.diffXOffset += horizontalScrollStep
	p.viewportDirty = true
}

// Draw implements [Dialog].
// dialogSize returns the outer dialog width and maximum height for the
// given screen area, and whether the window is too small so the dialog
// must fill it. Diff views get more room than simple prompts.
func (p *Permissions) dialogSize(area uv.Rectangle) (width, maxHeight int, forceFullscreen bool) {
	forceFullscreen = area.Dx() <= minWindowWidth || area.Dy() <= minWindowHeight
	switch {
	case forceFullscreen || (p.fullscreen && p.hasDiffView()):
		width, maxHeight = area.Dx(), area.Dy()
	case p.hasDiffView():
		// Wide for side-by-side diffs, capped for readability.
		width = min(int(float64(area.Dx())*diffSizeRatio), diffMaxWidth)
		maxHeight = int(float64(area.Dy()) * diffSizeRatio)
	default:
		// Narrower for simple content like commands and URLs.
		width = min(int(float64(area.Dx())*simpleSizeRatio), simpleMaxWidth)
		maxHeight = int(float64(area.Dy()) * simpleHeightRatio)
	}
	return width, maxHeight, forceFullscreen
}

// contentViewportHeight returns the height for the scrollable content
// viewport given the height taken by the fixed chrome (fixedHeight) and
// the content's natural height. Simple prompts shrink to fit their
// content; diff and fullscreen views always take all remaining height.
func (p *Permissions) contentViewportHeight(forceFullscreen bool, maxHeight, fixedHeight, contentHeight int) int {
	if p.hasDiffView() || forceFullscreen {
		return maxHeight - fixedHeight
	}
	if fixedHeight+contentHeight < maxHeight {
		return max(contentHeight, 3)
	}
	return max(maxHeight-fixedHeight, 3)
}

func (p *Permissions) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := p.com.Styles
	width, maxHeight, forceFullscreen := p.dialogSize(area)
	dialogStyle := t.Dialog.View.Width(width).Padding(0, 1)
	// The dialog fills the screen when forced small or when a diff is
	// expanded; center the buttons then instead of hugging the far edge.
	fullscreen := forceFullscreen || (p.fullscreen && p.hasDiffView())

	contentWidth := p.calculateContentWidth(width)
	header := p.renderHeader(contentWidth)
	navigator, fileHits := p.renderFileNavigator(contentWidth)
	navigatorHeight := 0
	if navigator != "" {
		navigatorHeight = 1 + lipgloss.Height(navigator)
	}
	buttons, buttonRects := p.layoutButtons(contentWidth, fullscreen)
	// Pack the hints to the content width so they truncate cleanly instead
	// of overflowing. The dialog frame supplies the padding, so this renders
	// the hint line without the extra help view inset that renderDialogHelp
	// applies for RenderContext dialogs.
	helpView := shortHelpLine(&p.help, p.ShortHelp(), contentWidth)

	p.defaultDiffSplitMode = width >= splitModeMinWidth

	// Pre-render content to measure its actual height, then fit the
	// scrollable viewport into whatever height the fixed chrome leaves.
	renderedContent := p.renderContent(contentWidth)
	contentHeight := lipgloss.Height(renderedContent)
	fixedHeight := lipgloss.Height(header) + navigatorHeight + lipgloss.Height(buttons) +
		lipgloss.Height(helpView) + dialogStyle.GetVerticalFrameSize() + layoutSpacingLines
	availableHeight := p.contentViewportHeight(forceFullscreen, maxHeight, fixedHeight, contentHeight)

	// Determine if scrollbar is needed.
	needsScrollbar := p.hasDiffView() || contentHeight > availableHeight
	viewportWidth := contentWidth
	if needsScrollbar {
		viewportWidth = contentWidth - 1 // Reserve space for scrollbar.
	}

	if p.viewport.Width() != viewportWidth {
		// Mark content as dirty if width has changed.
		p.viewportDirty = true
		renderedContent = p.renderContent(viewportWidth)
	}

	var content string
	p.viewport.SetWidth(viewportWidth)
	p.viewport.SetHeight(availableHeight)
	if p.viewportDirty {
		p.viewport.SetContent(renderedContent)
		p.viewportWidth = p.viewport.Width()
		p.viewportDirty = false
	} else {
		// SetHeight does not clamp the offset; only SetContent does. Re-set
		// it so a taller viewport does not stay scrolled past the end.
		p.viewport.SetYOffset(p.viewport.YOffset())
	}
	content = p.viewport.View()
	if needsScrollbar {
		content = joinScrollbar(t, content, availableHeight, p.viewport.TotalLineCount(), availableHeight, p.viewport.YOffset())
	}

	parts := []string{header}
	if navigator != "" {
		parts = append(parts, "", navigator)
	}
	if content != "" {
		parts = append(parts, "", content)
	}
	parts = append(parts, "", buttons, "", helpView)

	innerContent := lipgloss.JoinVertical(lipgloss.Left, parts...)
	rendered := dialogStyle.Render(innerContent)

	if height := lipgloss.Height(rendered); height != p.lastViewHeight {
		// A reflow moves the buttons; a hover recorded against the old
		// layout would point at nothing (or the wrong choice).
		p.lastViewHeight = height
		p.hoverButton = -1
	}

	// The button block sits below the header, the optional blank +
	// navigator, the optional blank + content, and one blank separator.
	buttonsOffset := lipgloss.Height(header)
	if navigator != "" {
		buttonsOffset += 1 + lipgloss.Height(navigator)
	}
	if content != "" {
		buttonsOffset += 1 + lipgloss.Height(content)
	}
	buttonsOffset += 1

	viewWidth, viewHeight := lipgloss.Size(rendered)
	dialogArea := common.CenterRect(area, min(viewWidth, area.Dx()), min(viewHeight, area.Dy()))
	innerX := dialogArea.Min.X +
		dialogStyle.GetMarginLeft() + dialogStyle.GetBorderLeftSize() + dialogStyle.GetPaddingLeft()
	innerY := dialogArea.Min.Y +
		dialogStyle.GetMarginTop() + dialogStyle.GetBorderTopSize() + dialogStyle.GetPaddingTop()
	p.buttonRects = p.buttonRects[:0]
	for _, rect := range buttonRects {
		p.buttonRects = append(p.buttonRects, rect.Add(image.Pt(innerX, innerY+buttonsOffset)))
	}
	p.fileRects = p.fileRects[:0]
	if navigator != "" {
		navigatorOffset := lipgloss.Height(header) + 1
		for _, hit := range fileHits {
			p.fileRects = append(p.fileRects, fileHit{
				index: hit.index,
				rect:  hit.rect.Add(image.Pt(innerX, innerY+navigatorOffset)),
			})
		}
	}

	DrawCenterCursor(scr, area, rendered, nil)
	return nil
}

func (p *Permissions) renderHeader(contentWidth int) string {
	t := p.com.Styles

	title := common.DialogTitle(t, "Permission Required", contentWidth-t.Dialog.Title.GetHorizontalFrameSize(), t.Dialog.TitleGradFromColor, t.Dialog.TitleGradToColor)
	title = t.Dialog.Title.Render(title)

	lines := []string{title}

	// Add warning for dangerous commands, naming what tripped the check so
	// the user can judge it rather than just be alarmed by it. The reason
	// names a shell construct where it cannot name a command, and those
	// run long, so the line wraps rather than clipping: a warning cut off
	// mid-phrase is worse than one that costs a second line.
	if p.permission.Danger != "" {
		warning := lipgloss.NewStyle().
			Foreground(t.Status.WarnIndicator.GetBackground()).
			Width(contentWidth).
			Render(ansi.Wordwrap("⚠ Potentially dangerous: "+p.permission.Danger, contentWidth, ""))
		lines = append(lines, "", warning)
	}

	lines = append(lines, "")

	// Tool info.
	toolLine := p.renderToolName(contentWidth)
	lines = append(lines, toolLine)

	// Show generic Path only for tools that don't render their own file/path line.
	switch p.permission.ToolName {
	case tools.EditToolName, tools.WriteToolName, tools.MultiEditToolName,
		tools.ViewToolName, tools.DownloadToolName, tools.LSToolName:
		// These tools show their own File/Directory line below.
	default:
		lines = append(lines, p.renderKeyValue("Path", fsext.PrettyPath(p.permission.Path), contentWidth))
	}

	// Add tool-specific header info.
	switch p.permission.ToolName {
	case tools.BashToolName:
		if params, ok := p.permission.Params.(tools.BashPermissionsParams); ok {
			lines = append(lines, p.renderKeyValue("Desc", params.Description, contentWidth))
		}
	case tools.DownloadToolName:
		if params, ok := p.permission.Params.(tools.DownloadPermissionsParams); ok {
			lines = append(lines, p.renderKeyValue("URL", params.URL, contentWidth))
			lines = append(lines, p.renderKeyValue("File", fsext.PrettyPath(params.FilePath), contentWidth))
		}
	case tools.EditToolName, tools.WriteToolName, tools.MultiEditToolName, tools.ViewToolName:
		var filePath string
		switch params := p.permission.Params.(type) {
		case tools.EditPermissionsParams:
			filePath = params.FilePath
		case tools.WritePermissionsParams:
			filePath = params.FilePath
		case tools.MultiEditPermissionsParams:
			filePath = params.FilePath
		case tools.ViewPermissionsParams:
			filePath = params.FilePath
		}
		if filePath != "" {
			lines = append(lines, p.renderKeyValue("File", fsext.PrettyPath(filePath), contentWidth))
		}
	case tools.LSToolName:
		if params, ok := p.permission.Params.(tools.LSPermissionsParams); ok {
			lines = append(lines, p.renderKeyValue("Directory", fsext.PrettyPath(params.Path), contentWidth))
		}
	}

	if p.permission.DisplayReason != "" {
		lines = append(lines, p.renderKeyValue("Reason", p.permission.DisplayReason, contentWidth))
	}
	if p.permission.Reason != "" && p.permission.Reason != p.permission.DisplayReason {
		label := "Reason"
		if p.permission.DisplayReason != "" {
			label = "Details"
		}
		lines = append(lines, p.renderKeyValue(label, p.permission.Reason, contentWidth))
	}

	return lipgloss.JoinVertical(lipgloss.Left, lines...)
}

func (p *Permissions) renderKeyValue(key, value string, width int) string {
	t := p.com.Styles
	keyStyle := t.Dialog.Permissions.KeyText
	valueStyle := t.Dialog.Permissions.ValueText

	keyStr := keyStyle.Render(key)
	valueStr := valueStyle.Width(width - lipgloss.Width(keyStr) - 1).Render(" " + value)

	return lipgloss.JoinHorizontal(lipgloss.Left, keyStr, valueStr)
}

func (p *Permissions) renderToolName(width int) string {
	toolName := p.permission.ToolName

	// Check if this is an MCP tool (format: mcp_<mcpname>_<toolname>).
	if strings.HasPrefix(toolName, "mcp_") {
		parts := strings.SplitN(toolName, "_", 3)
		if len(parts) == 3 {
			mcpName := prettyName(parts[1])
			toolPart := prettyName(parts[2])
			toolName = fmt.Sprintf("%s %s %s", mcpName, styles.ArrowRightIcon, toolPart)
		}
	}

	return p.renderKeyValue("Tool", toolName, width)
}

// prettyName converts snake_case or kebab-case to Title Case.
func prettyName(name string) string {
	name = strings.ReplaceAll(name, "_", " ")
	name = strings.ReplaceAll(name, "-", " ")
	return stringext.Capitalize(name)
}

func (p *Permissions) renderContent(width int) string {
	if p.hasToolCallContent() {
		return p.renderToolCallContent(width)
	}
	switch p.permission.ToolName {
	case tools.BashToolName:
		return p.renderBashContent(width)
	case tools.EditToolName:
		return p.renderEditContent(width)
	case tools.WriteToolName:
		return p.renderWriteContent(width)
	case tools.MultiEditToolName:
		return p.renderMultiEditContent(width)
	case tools.DownloadToolName:
		return p.renderDownloadContent(width)
	case tools.FetchToolName:
		return p.renderFetchContent(width)
	case tools.ViewToolName:
		return p.renderViewContent(width)
	case tools.LSToolName:
		return p.renderLSContent(width)
	default:
		return p.renderDefaultContent(width)
	}
}

// renderToolCallContent renders what the agent attached to the tool call:
// text and terminal references, plus the selected file's diff. The file
// navigator above this viewport chooses which diff is shown.
func (p *Permissions) renderToolCallContent(width int) string {
	var parts []string
	var texts []string
	for _, content := range p.permission.ToolCall.Content {
		switch content.Type {
		case permission.ToolCallContentText:
			if text := strings.TrimSpace(content.Text); text != "" {
				texts = append(texts, text)
			}
		case permission.ToolCallContentTerminal:
			if content.TerminalID != "" {
				texts = append(texts, "Terminal: "+content.TerminalID)
			}
		}
	}
	if len(texts) > 0 {
		parts = append(parts, p.renderContentPanel(strings.Join(texts, "\n\n"), width))
	}
	if len(p.files) > 0 {
		if p.selectedFile >= len(p.files) {
			p.selectedFile = 0
		}
		file := p.files[p.selectedFile]
		parts = append(parts, p.renderDiff(file.path, file.oldText, file.newText, width))
	}
	return strings.Join(parts, "\n\n")
}

// renderFileNavigator renders the per-file rows shown above the diff, with
// each file's +N/-M change counts. It returns the clickable rows it drew.
// Only the files around the selection are shown once there are more than
// [maxVisibleFileRows] of them.
func (p *Permissions) renderFileNavigator(contentWidth int) (string, []fileHit) {
	if len(p.files) < 2 {
		return "", nil
	}

	t := p.com.Styles
	visible := min(len(p.files), maxVisibleFileRows)
	start := 0
	if p.selectedFile >= visible {
		start = p.selectedFile - visible + 1
	}
	if start+visible > len(p.files) {
		start = len(p.files) - visible
	}

	lines := make([]string, 0, visible)
	hits := make([]fileHit, 0, visible)
	for i := start; i < start+visible; i++ {
		file := p.files[i]
		style := t.Dialog.NormalItem
		if i == p.selectedFile {
			style = t.Dialog.SelectedItem
		}
		marker := "  "
		if i == p.selectedFile {
			marker = "▸ "
		}
		additions := t.Files.Additions
		deletions := t.Files.Deletions
		if i == p.selectedFile {
			// Keep the selected row's background continuous behind the
			// differently colored counts.
			additions = additions.Background(style.GetBackground())
			deletions = deletions.Background(style.GetBackground())
		}
		counts := additions.Render(fmt.Sprintf("+%d", file.additions)) +
			" " + deletions.Render(fmt.Sprintf("-%d", file.removals))

		innerWidth := contentWidth - style.GetHorizontalFrameSize()
		pathWidth := innerWidth - ansi.StringWidth(marker) - ansi.StringWidth(counts) - 1
		path := ansi.Truncate(fsext.PrettyPath(file.path), max(pathWidth, 1), "…")
		line := marker + path + " " + counts
		line = ansi.Truncate(line, innerWidth, "…")
		line += strings.Repeat(" ", max(0, innerWidth-ansi.StringWidth(line)))

		lines = append(lines, style.Width(contentWidth).Render(line))
		hits = append(hits, fileHit{
			index: i,
			rect:  image.Rect(0, len(lines)-1, contentWidth, len(lines)),
		})
	}
	return strings.Join(lines, "\n"), hits
}

func (p *Permissions) renderBashContent(width int) string {
	params, ok := p.permission.Params.(tools.BashPermissionsParams)
	if !ok {
		return ""
	}

	cmd := common.StripBashDisplayPrefix(params.Command, p.com.Workspace.WorkingDir())
	command, err := common.SyntaxHighlightLexerName(p.com.Styles, cmd, "bash", p.com.Styles.Dialog.ContentPanelBg)
	if err != nil {
		command = cmd
	}
	return p.renderContentPanel(command, width)
}

func (p *Permissions) renderEditContent(contentWidth int) string {
	params, ok := p.permission.Params.(tools.EditPermissionsParams)
	if !ok {
		return ""
	}
	return p.renderDiff(params.FilePath, params.OldContent, params.NewContent, contentWidth)
}

func (p *Permissions) renderWriteContent(contentWidth int) string {
	params, ok := p.permission.Params.(tools.WritePermissionsParams)
	if !ok {
		return ""
	}
	return p.renderDiff(params.FilePath, params.OldContent, params.NewContent, contentWidth)
}

func (p *Permissions) renderMultiEditContent(contentWidth int) string {
	params, ok := p.permission.Params.(tools.MultiEditPermissionsParams)
	if !ok {
		return ""
	}
	return p.renderDiff(params.FilePath, params.OldContent, params.NewContent, contentWidth)
}

func (p *Permissions) renderDiff(filePath, oldContent, newContent string, contentWidth int) string {
	if !p.viewportDirty {
		if p.isSplitMode() {
			return p.splitDiffContent
		}
		return p.unifiedDiffContent
	}

	isSplitMode := p.isSplitMode()
	formatter := common.DiffFormatter(p.com.Styles).
		Before(fsext.PrettyPath(filePath), oldContent).
		After(fsext.PrettyPath(filePath), newContent).
		XOffset(p.diffXOffset).
		Width(contentWidth)

	var result string
	if isSplitMode {
		formatter = formatter.Split()
		p.splitDiffContent = formatter.String()
		result = p.splitDiffContent
	} else {
		formatter = formatter.Unified()
		p.unifiedDiffContent = formatter.String()
		result = p.unifiedDiffContent
	}

	return result
}

func (p *Permissions) renderDownloadContent(width int) string {
	params, ok := p.permission.Params.(tools.DownloadPermissionsParams)
	if !ok {
		return ""
	}

	content := fmt.Sprintf("URL: %s\nFile: %s", params.URL, fsext.PrettyPath(params.FilePath))
	if params.Timeout > 0 {
		content += fmt.Sprintf("\nTimeout: %ds", params.Timeout)
	}

	return p.renderContentPanel(content, width)
}

func (p *Permissions) renderFetchContent(width int) string {
	params, ok := p.permission.Params.(tools.FetchPermissionsParams)
	if !ok {
		return ""
	}

	return p.renderContentPanel(params.URL, width)
}

func (p *Permissions) renderViewContent(width int) string {
	params, ok := p.permission.Params.(tools.ViewPermissionsParams)
	if !ok {
		return ""
	}

	content := fmt.Sprintf("File: %s", fsext.PrettyPath(params.FilePath))
	if params.Offset > 0 {
		content += fmt.Sprintf("\nStarting from line: %d", params.Offset+1)
	}
	if params.Limit > 0 && params.Limit != 2000 {
		content += fmt.Sprintf("\nLines to read: %d", params.Limit)
	}

	return p.renderContentPanel(content, width)
}

func (p *Permissions) renderLSContent(width int) string {
	params, ok := p.permission.Params.(tools.LSPermissionsParams)
	if !ok {
		return ""
	}

	content := fmt.Sprintf("Directory: %s", fsext.PrettyPath(params.Path))
	if len(params.Ignore) > 0 {
		content += fmt.Sprintf("\nIgnore patterns: %s", strings.Join(params.Ignore, ", "))
	}

	return p.renderContentPanel(content, width)
}

func (p *Permissions) renderDefaultContent(width int) string {
	t := p.com.Styles
	var content string
	// do not add the description for mcp tools
	if !strings.HasPrefix(p.permission.ToolName, "mcp_") {
		content = p.permission.Description
	}

	// Pretty-print JSON params if available.
	if p.permission.Params != nil {
		var paramStr string
		if str, ok := p.permission.Params.(string); ok {
			paramStr = str
		} else {
			paramStr = fmt.Sprintf("%v", p.permission.Params)
		}

		var parsed any
		if err := json.Unmarshal([]byte(paramStr), &parsed); err == nil {
			if b, err := json.MarshalIndent(parsed, "", "  "); err == nil {
				jsonContent := string(b)
				highlighted, err := common.SyntaxHighlight(t, jsonContent, "params.json", t.Dialog.Permissions.ParamsBg)
				if err == nil {
					jsonContent = highlighted
				}
				if content != "" {
					content += "\n\n"
				}
				content += jsonContent
			}
		} else if paramStr != "" {
			if content != "" {
				content += "\n\n"
			}
			content += paramStr
		}
	}

	if content == "" {
		return ""
	}

	return p.renderContentPanel(strings.TrimSpace(content), width)
}

// renderContentPanel renders content in a panel with the full width.
func (p *Permissions) renderContentPanel(content string, width int) string {
	panelStyle := p.com.Styles.Dialog.ContentPanel
	return panelStyle.Width(width).Render(content)
}

// renderButtonGroup renders the permission buttons joined by spacing. On a
// flagged request the approving buttons are painted in the negative style,
// because approving is the destructive choice here and it should not wear
// the same inviting highlight it does on an ordinary prompt.
func (p *Permissions) renderButtonGroup(spacing string) string {
	t := p.com.Styles
	approveStyles := t
	if p.permission.Danger != "" {
		danger := *t
		danger.Button.Focused = danger.Button.Negative
		approveStyles = &danger
	}

	options := p.optionsList()
	parts := make([]string, len(options))
	for i, o := range options {
		st := t
		if o.action != PermissionDeny {
			st = approveStyles
		}
		text, underline := o.text, o.underlineIndex
		if o.action == PermissionAllowForSession && o.optionID == "" {
			text, underline = p.sessionButtonLabel(o)
		}
		parts[i] = common.Button(st, common.ButtonOpts{
			Text:           text,
			UnderlineIndex: underline,
			Selected:       p.selectedOption == i,
		})
	}

	return strings.Join(parts, spacing)
}

// sessionButtonLabel returns the "allow for session" button's text and
// underline position. When the session grant for a shell command covers
// every call of its program, the button names the program so the user can
// see how far the approval reaches.
func (p *Permissions) sessionButtonLabel(o permissionOption) (string, int) {
	params, ok := p.permission.Params.(tools.BashPermissionsParams)
	if !ok || params.SessionProgram == "" {
		return o.text, o.underlineIndex
	}
	prefix := "Allow " + params.SessionProgram + " for "
	return prefix + "Session", ansi.StringWidth(prefix)
}

// buttonOpts returns the render options for every permission button,
// including the pointer hover state. It never changes selectedOption.
func (p *Permissions) buttonOpts() []common.ButtonOpts {
	options := p.optionsList()
	opts := make([]common.ButtonOpts, len(options))
	for i, o := range options {
		text, underline := o.text, o.underlineIndex
		if o.action == PermissionAllowForSession && o.optionID == "" {
			text, underline = p.sessionButtonLabel(o)
		}
		opts[i] = common.ButtonOpts{
			Text:           text,
			UnderlineIndex: underline,
			Selected:       p.selectedOption == i,
			Hovered:        p.hoverButton == i,
		}
	}
	return opts
}

// buttonStyleFor returns the style family for a button. On a flagged request
// the approving buttons are negative, because approving is the destructive
// choice there.
func (p *Permissions) buttonStyleFor(index int) *styles.Styles {
	t := p.com.Styles
	options := p.optionsList()
	if p.permission.Danger != "" && index < len(options) && options[index].action != PermissionDeny {
		danger := *t
		danger.Button.Focused = danger.Button.Negative
		return &danger
	}
	return t
}

// layoutButtons renders the button block at contentWidth and returns the
// block plus the content-relative rectangle of each button. Buttons align
// right when they fit on one line (centered for fullscreen), and stack
// centered when the dialog is too narrow.
func (p *Permissions) layoutButtons(contentWidth int, fullscreen bool) (string, []image.Rectangle) {
	opts := p.buttonOpts()
	parts := make([]string, len(opts))
	widths := make([]int, len(opts))
	total := 0
	for i := range opts {
		parts[i] = common.Button(p.buttonStyleFor(i), opts[i])
		widths[i] = lipgloss.Width(parts[i])
		total += widths[i]
	}
	spacing := 2
	total += spacing * (len(parts) - 1)

	if total <= contentWidth {
		start := contentWidth - total
		if fullscreen {
			start = max(0, (contentWidth-total)/2)
		}
		rects := make([]image.Rectangle, len(parts))
		x := start
		for i, w := range widths {
			rects[i] = image.Rect(x, 0, x+w, 1)
			x += w + spacing
		}
		return strings.Repeat(" ", start) + strings.Join(parts, "  "), rects
	}

	lines := make([]string, len(parts))
	rects := make([]image.Rectangle, len(parts))
	for i, part := range parts {
		start := max(0, (contentWidth-widths[i])/2)
		lines[i] = strings.Repeat(" ", start) + part
		rects[i] = image.Rect(start, i, start+widths[i], i+1)
	}
	return strings.Join(lines, "\n"), rects
}

// buttonAt returns the index of the button under the given screen cell, or
// -1. It uses the rectangles recorded by the last Draw.
func (p *Permissions) buttonAt(x, y int) int {
	point := image.Pt(x, y)
	for i, rect := range p.buttonRects {
		if point.In(rect) {
			return i
		}
	}
	return -1
}

// HandlesHover implements [HoverDialog].
func (p *Permissions) HandlesHover() bool {
	return len(p.buttonRects) > 0
}

func (p *Permissions) canScroll() bool {
	if p.hasDiffView() {
		// Diff views can always scroll.
		return true
	}
	// For non-diff content, check if viewport has scrollable content.
	return !p.viewport.AtTop() || !p.viewport.AtBottom()
}

// ShortHelp implements [help.KeyMap].
func (p *Permissions) ShortHelp() []key.Binding {
	bindings := []key.Binding{
		p.keyMap.Choose,
		p.keyMap.Select,
		p.keyMap.Close,
	}

	if len(p.files) > 1 {
		bindings = append(bindings, p.keyMap.NextFile, p.keyMap.PrevFile)
	}

	if p.canScroll() {
		bindings = append(bindings, p.keyMap.Scroll)
	}

	if p.hasDiffView() {
		bindings = append(
			bindings,
			p.keyMap.ToggleDiffMode,
			p.keyMap.ToggleFullscreen,
		)
	}

	return bindings
}

// FullHelp implements [help.KeyMap].
func (p *Permissions) FullHelp() [][]key.Binding {
	return [][]key.Binding{p.ShortHelp()}
}
