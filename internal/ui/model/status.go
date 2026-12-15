package model

import (
	"image"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/util"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// DefaultStatusTTL is the default time-to-live for status messages.
const DefaultStatusTTL = 5 * time.Second

// Error and warning notices stay visible longer than routine info toasts so
// a failure is not lost before the user can read it. Errors are also
// clickable to open their full detail view.
const (
	ErrorStatusTTL = 30 * time.Second
	WarnStatusTTL  = 15 * time.Second
)

// badgeLeftInset is the number of cells between the status bar's left edge
// and the mode badge.
const badgeLeftInset = 1

// Status is the status bar and help model.
type Status struct {
	com      *common.Common
	hideHelp bool
	help     help.Model
	helpKm   help.KeyMap
	msg      util.InfoMsg

	// msgSeq identifies the message on screen; expiry timers carry it.
	msgSeq uint64

	// inputMode and permMode drive the mode badge shown before the help
	// hints.
	inputMode uiInputMode
	permMode  permission.PermissionMode

	// helpArea and noticeArea are the painted screen rects of the help
	// hints and the notification line, refreshed on every Draw so pointer
	// hits map onto what is visible. helpHovered tracks the pointer over
	// the help hints.
	helpArea    image.Rectangle
	noticeArea  image.Rectangle
	helpHovered bool

	// helpHoverSegment and helpSegments implement per-hint hover in short
	// help mode: the index of the hint under the pointer and the painted
	// screen columns of each rendered hint.
	helpHoverSegment int
	helpSegments     []helpSegment
}

// helpHintAction identifies what clicking a short-help hint does. Hints
// without a pointer action stay helpHintNone even though they still show a
// key binding for the keyboard.
type helpHintAction uint8

const (
	helpHintNone helpHintAction = iota
	helpHintOpenHelp
	helpHintToggleDetails
)

// helpHintActioner is optionally implemented by a help key map to map its
// bindings onto pointer actions. Status itself only renders and hit-tests
// the hints; the UI owns the actions.
type helpHintActioner interface {
	HelpHintAction(key.Binding) helpHintAction
}

// helpSegment is the screen column range of one short-help hint and the
// key binding it renders, so pointer clicks can replay the same key.
type helpSegment struct {
	start, end int
	action     helpHintAction
	binding    key.Binding
}

// NewStatus creates a new status bar and help model.
func NewStatus(com *common.Common, km help.KeyMap) *Status {
	s := new(Status)
	s.com = com
	s.help = help.New()
	s.help.Styles = com.Styles.Help
	s.helpKm = km
	s.helpHoverSegment = -1
	return s
}

// statusTTL returns the lifetime for msg: an explicit TTL wins, then the
// type's default (errors persist longer than routine info).
func statusTTL(msg util.InfoMsg) time.Duration {
	if msg.TTL > 0 {
		return msg.TTL
	}
	switch msg.Type {
	case util.InfoTypeError:
		return ErrorStatusTTL
	case util.InfoTypeWarn:
		return WarnStatusTTL
	default:
		return DefaultStatusTTL
	}
}

// Show puts msg on screen and returns the command that retires it once its
// TTL, or the type's default if unset, has passed.
func (s *Status) Show(msg util.InfoMsg) tea.Cmd {
	msg.Msg = util.SanitizeText(msg.Msg)
	ttl := statusTTL(msg)
	s.msg = msg
	s.msgSeq++
	seq := s.msgSeq
	return tea.Tick(ttl, func(time.Time) tea.Msg {
		return util.ClearStatusMsg{Seq: seq}
	})
}

// ClearInfoMsg clears the message on screen if seq still identifies it.
func (s *Status) ClearInfoMsg(seq uint64) {
	if seq == s.msgSeq {
		s.msg = util.InfoMsg{}
	}
}

// CurrentMsg returns the notice currently painted.
func (s *Status) CurrentMsg() util.InfoMsg {
	return s.msg
}

// CanExpand reports whether the current notice has a detail view worth
// opening (errors and warnings can be long or multiline).
func (s *Status) CanExpand() bool {
	return (s.msg.Type == util.InfoTypeError || s.msg.Type == util.InfoTypeWarn) && !s.msg.IsEmpty()
}

// SetMode sets the input mode and permission mode used for the mode badge.
func (s *Status) SetMode(mode uiInputMode, permMode permission.PermissionMode) {
	s.inputMode = mode
	s.permMode = permMode
}

// modeBadge renders the badge for the current mode, or an empty string in
// the default coding mode.
func (s *Status) modeBadge() string {
	t := s.com.Styles
	// Mirror the editor prompt precedence: planning wins over YOLO, which
	// can be carried into plan mode.
	if s.inputMode == uiInputModePlan {
		return t.Status.ModeBadgePlan.String()
	}
	switch s.permMode {
	case permission.PermissionModeSysadmin:
		return t.Status.ModeBadgeSysadmin.String()
	case permission.PermissionModeYolo:
		return t.Status.ModeBadgeYolo.String()
	}
	return ""
}

// SetWidth sets the width of the status bar and help view.
func (s *Status) SetWidth(width int) {
	helpStyle := s.com.Styles.Status.Help
	horizontalPadding := helpStyle.GetPaddingLeft() + helpStyle.GetPaddingRight()
	s.help.SetWidth(width - horizontalPadding)
}

// ShowingAll returns whether the full help view is shown.
func (s *Status) ShowingAll() bool {
	return s.help.ShowAll
}

// ToggleHelp toggles the full help view.
func (s *Status) ToggleHelp() {
	s.help.ShowAll = !s.help.ShowAll
}

// SetHideHelp sets whether the app is on the onboarding flow.
func (s *Status) SetHideHelp(hideHelp bool) {
	s.hideHelp = hideHelp
}

// HelpArea returns the painted rect of the help hints, zero when hidden.
func (s *Status) HelpArea() image.Rectangle {
	return s.helpArea
}

// NoticeArea returns the painted rect of the notification line, zero when
// no message is shown.
func (s *Status) NoticeArea() image.Rectangle {
	return s.noticeArea
}

// SetHelpHoverAt updates the help hints' pointer affordance for the pointer
// at (x, y) and reports whether it changed. In full help mode any point over
// the hints highlights the whole bar; in short help mode only the hint
// segment under the pointer is highlighted.
func (s *Status) SetHelpHoverAt(x, y int) bool {
	hovered, segment := false, -1
	if !s.helpArea.Empty() && image.Pt(x, y).In(s.helpArea) {
		if s.help.ShowAll {
			hovered = true
		} else if segment = s.helpSegmentAt(x); segment >= 0 {
			hovered = true
		}
	}
	if s.helpHovered == hovered && s.helpHoverSegment == segment {
		return false
	}
	s.helpHovered = hovered
	s.helpHoverSegment = segment
	return true
}

// helpSegmentAt returns the index of the painted hint containing screen
// column x, or -1 when x is over a separator, padding, or no hint.
func (s *Status) helpSegmentAt(x int) int {
	for i, seg := range s.helpSegments {
		if x >= seg.start && x < seg.end {
			return i
		}
	}
	return -1
}

// HelpActionAt returns the pointer action for the hint painted at (x, y), or
// helpHintNone when the cell is not over an actionable hint.
func (s *Status) HelpActionAt(x, y int) helpHintAction {
	if s.helpArea.Empty() || !image.Pt(x, y).In(s.helpArea) {
		return helpHintNone
	}
	if s.help.ShowAll {
		return helpHintOpenHelp
	}
	if i := s.helpSegmentAt(x); i >= 0 {
		return s.helpSegments[i].action
	}
	return helpHintNone
}

// HelpBindingAt returns the key binding rendered by the short-help hint at
// (x, y). Full help is a multi-column block without per-hint segments, so
// it reports false and keeps its whole-bar behavior.
func (s *Status) HelpBindingAt(x, y int) (key.Binding, bool) {
	if s.helpArea.Empty() || !image.Pt(x, y).In(s.helpArea) || s.help.ShowAll {
		return key.Binding{}, false
	}
	if i := s.helpSegmentAt(x); i >= 0 {
		return s.helpSegments[i].binding, true
	}
	return key.Binding{}, false
}

// helpStyles returns the help model's styles, underlined while the pointer
// is over the hints in full help mode. The affordance is applied here, at
// the model's style level, rather than by re-wrapping the rendered help
// view: styling that view would re-escape its ANSI sequences and leak them
// as literal text. Short help mode underlines only the hovered segment, in
// [Status.shortHelpLine].
func (s *Status) helpStyles() help.Styles {
	st := s.com.Styles.Help
	if !s.helpHovered || !s.help.ShowAll {
		return st
	}
	st.Ellipsis = st.Ellipsis.Underline(true)
	st.ShortKey = st.ShortKey.Underline(true)
	st.ShortDesc = st.ShortDesc.Underline(true)
	st.ShortSeparator = st.ShortSeparator.Underline(true)
	st.FullKey = st.FullKey.Underline(true)
	st.FullDesc = st.FullDesc.Underline(true)
	st.FullSeparator = st.FullSeparator.Underline(true)
	return st
}

// shortHelpLine renders the short help hints the same way
// help.Model.ShortHelpView does, but in per-hint segments. It records each
// rendered hint's column range so hover can underline exactly one of them.
// Rendering the key and description separately from their styles, instead of
// re-styling an already-styled line, keeps ANSI sequences intact.
func (s *Status) shortHelpLine() (string, []helpSegment) {
	bindings := s.helpKm.ShortHelp()
	if len(bindings) == 0 {
		return "", nil
	}

	var (
		b     strings.Builder
		total int
		segs  []helpSegment
	)
	separator := s.help.Styles.ShortSeparator.Inline(true).Render(s.help.ShortSeparator)
	for i, kb := range bindings {
		if !kb.Enabled() {
			continue
		}

		var sep string
		if total > 0 && i < len(bindings) {
			sep = separator
		}

		keyStyle := s.help.Styles.ShortKey
		descStyle := s.help.Styles.ShortDesc
		if s.helpHovered && s.helpHoverSegment == len(segs) {
			keyStyle = keyStyle.Underline(true)
			descStyle = descStyle.Underline(true)
		}
		item := keyStyle.Inline(true).Render(kb.Help().Key) + " " +
			descStyle.Inline(true).Render(kb.Help().Desc)
		w := lipgloss.Width(sep + item)

		if tail, ok := s.shouldAddHelpItem(total, w); !ok {
			if tail != "" {
				b.WriteString(tail)
			}
			break
		}

		start := total + lipgloss.Width(sep)
		b.WriteString(sep)
		b.WriteString(item)
		action := helpHintNone
		if actioner, ok := s.helpKm.(helpHintActioner); ok {
			action = actioner.HelpHintAction(kb)
		}
		segs = append(segs, helpSegment{
			start:   start,
			end:     start + lipgloss.Width(item),
			action:  action,
			binding: kb,
		})
		total += w
	}
	return b.String(), segs
}

// shouldAddHelpItem mirrors help.Model.shouldAddItem so short help
// truncation and ellipsis placement stay identical to the bubbles view.
func (s *Status) shouldAddHelpItem(totalWidth, width int) (string, bool) {
	if s.help.Width() > 0 && totalWidth+width > s.help.Width() {
		tail := " " + s.help.Styles.Ellipsis.Inline(true).Render(s.help.Ellipsis)
		if totalWidth+lipgloss.Width(tail) < s.help.Width() {
			return tail, false
		}
	}
	return "", true
}

// Draw draws the status bar onto the screen.
func (s *Status) Draw(scr uv.Screen, area uv.Rectangle) {
	s.helpArea = image.Rectangle{}
	s.noticeArea = image.Rectangle{}
	if !s.hideHelp {
		helpStyle := s.com.Styles.Status.Help
		helpWidth := area.Dx() - helpStyle.GetPaddingLeft() - helpStyle.GetPaddingRight()
		badge := s.modeBadge()
		if badge != "" {
			// Shrink the hints so the badge does not push them past the
			// status area.
			helpWidth -= lipgloss.Width(badge) + 1 + badgeLeftInset
		}
		s.help.SetWidth(max(0, helpWidth))
		s.help.Styles = s.helpStyles()
		var segments []helpSegment
		var helpText string
		if s.help.ShowAll {
			// Full help is a multi-column block; per-hint hover is left to
			// the whole-bar affordance.
			helpText = s.help.View(s.helpKm)
		} else {
			helpText, segments = s.shortHelpLine()
		}
		helpView := helpStyle.Render(helpText)
		prefixWidth := 0
		if badge != "" {
			// Indent the rows after the first so the expanded help lines up
			// with the hints on the badge row.
			prefixWidth = badgeLeftInset + lipgloss.Width(badge) + 1
			indent := strings.Repeat(" ", prefixWidth)
			helpView = strings.ReplaceAll(helpView, "\n", "\n"+indent)
			helpView = strings.Repeat(" ", badgeLeftInset) + badge + " " + helpView
		}
		offset := area.Min.X + helpStyle.GetPaddingLeft() + prefixWidth
		for i := range segments {
			segments[i].start += offset
			segments[i].end += offset
		}
		s.helpSegments = segments
		s.helpArea = image.Rect(
			area.Min.X, area.Min.Y,
			area.Min.X+min(lipgloss.Width(helpView), area.Dx()),
			area.Min.Y+min(lipgloss.Height(helpView), area.Dy()),
		)
		uv.NewStyledString(helpView).Draw(scr, area)
	}

	// Render notifications
	if s.msg.IsEmpty() {
		return
	}
	s.noticeArea = image.Rect(area.Min.X, area.Min.Y, area.Max.X, area.Min.Y+1)

	var indStyle lipgloss.Style
	var msgStyle lipgloss.Style
	// Mode banners show the same badge that sits next to the help hints, so
	// they honor the same left inset to keep the indicator from jumping when
	// the banner appears or expires.
	indInset := 0
	switch s.msg.Type {
	case util.InfoTypePlan:
		indStyle = s.com.Styles.Status.ModeBannerPlanBadge
		msgStyle = s.com.Styles.Status.ModeBannerPlan
		indInset = badgeLeftInset
	case util.InfoTypeYolo:
		indStyle = s.com.Styles.Status.ModeBannerYoloBadge
		msgStyle = s.com.Styles.Status.ModeBannerYolo
		indInset = badgeLeftInset
	case util.InfoTypeSysadmin:
		indStyle = s.com.Styles.Status.ModeBannerSysadminBadge
		msgStyle = s.com.Styles.Status.ModeBannerSysadmin
		indInset = badgeLeftInset
	case util.InfoTypeError:
		indStyle = s.com.Styles.Status.ErrorIndicator
		msgStyle = s.com.Styles.Status.ErrorMessage
	case util.InfoTypeWarn:
		indStyle = s.com.Styles.Status.WarnIndicator
		msgStyle = s.com.Styles.Status.WarnMessage
	case util.InfoTypeUpdate:
		indStyle = s.com.Styles.Status.UpdateIndicator
		msgStyle = s.com.Styles.Status.UpdateMessage
	case util.InfoTypeInfo:
		indStyle = s.com.Styles.Status.InfoIndicator
		msgStyle = s.com.Styles.Status.InfoMessage
	case util.InfoTypeSuccess:
		indStyle = s.com.Styles.Status.SuccessIndicator
		msgStyle = s.com.Styles.Status.SuccessMessage
	}

	ind := indStyle.String()
	indWidth := lipgloss.Width(ind)
	msgPad := msgStyle.GetPaddingLeft() + msgStyle.GetPaddingRight()
	avail := max(0, area.Dx()-indWidth-msgPad-indInset)
	msg := util.SanitizeLine(s.msg.Msg)
	msg = ansi.Truncate(msg, max(0, avail), "…")
	if w := lipgloss.Width(msg); w < avail {
		msg += strings.Repeat(" ", avail-w)
	}
	info := msgStyle.Render(msg)

	// Draw the info message over the help view
	uv.NewStyledString(strings.Repeat(" ", indInset)+ind+info).Draw(scr, area)
}
