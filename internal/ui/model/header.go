package model

import (
	"image"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/styles"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

const (
	headerDiag           = "╱"
	minHeaderDiags       = 3
	leftPadding          = 1
	rightPadding         = 1
	diagToDetailsSpacing = 1 // space between diagonal pattern and details section
)

type header struct {
	// cached logo and compact logo
	logo        string
	compactLogo string
	// detailsHintArea is the painted screen rect of the compact ctrl+d
	// hint, zero when the hint is absent or truncated away.
	detailsHintArea image.Rectangle

	com     *common.Common
	width   int
	compact bool
}

// newHeader creates a new header model.
func newHeader(com *common.Common) *header {
	h := &header{
		com: com,
	}
	h.refresh()
	return h
}

// refresh rebuilds cached logo strings using the current styles. Call
// after the theme changes.
func (h *header) refresh() {
	t := h.com.Styles
	h.compactLogo = t.Header.Charm.Render(" Charm™") + " " +
		styles.ApplyBoldForegroundGrad(t.Header.LogoGradCanvas, "CRUSH", t.Header.LogoGradFromColor, t.Header.LogoGradToColor) + " "
	// Force drawHeader to re-render the wide logo on the next frame.
	h.width = 0
	h.logo = ""
}

// drawHeader draws the header for the given session.
func (h *header) drawHeader(
	scr uv.Screen,
	area uv.Rectangle,
	session *session.Session,
	compact bool,
	detailsOpen bool,
	hintHovered bool,
	width int,
	gitBranch string,
) {
	t := h.com.Styles
	if width != h.width || compact != h.compact {
		h.logo = renderLogo(h.com.Styles, compact, width)
	}

	h.width = width
	h.compact = compact
	h.detailsHintArea = image.Rectangle{}

	if !compact || session == nil {
		uv.NewStyledString(h.logo).Draw(scr, area)
		return
	}

	if session.ID == "" {
		return
	}

	var b strings.Builder
	b.WriteString(h.compactLogo)

	availDetailWidth := width - leftPadding - rightPadding - lipgloss.Width(b.String()) - minHeaderDiags - diagToDetailsSpacing
	details, hintOffset := renderHeaderDetails(
		h.com,
		session,
		detailsOpen,
		hintHovered,
		availDetailWidth,
		gitBranch,
	)

	remainingWidth := width -
		lipgloss.Width(b.String()) -
		lipgloss.Width(details) -
		leftPadding -
		rightPadding -
		diagToDetailsSpacing

	detailsStart := lipgloss.Width(b.String())
	if remainingWidth > 0 {
		b.WriteString(t.Header.Diagonals.Render(
			strings.Repeat(headerDiag, max(minHeaderDiags, remainingWidth)),
		))
		b.WriteString(" ")
		detailsStart += max(minHeaderDiags, remainingWidth) + 1
	}

	b.WriteString(details)

	if hintOffset >= 0 {
		hintWidth := headerHintWidth(t, detailsOpen)
		x := area.Min.X + leftPadding + detailsStart + hintOffset
		if x+hintWidth <= area.Max.X-rightPadding {
			h.detailsHintArea = image.Rect(x, area.Min.Y, x+hintWidth, area.Min.Y+1)
		}
	}

	view := uv.NewStyledString(
		t.Header.Wrapper.Padding(0, rightPadding, 0, leftPadding).Render(b.String()),
	)
	view.Draw(scr, area)
}

// headerHintWidth returns the painted width of the compact ctrl+d hint.
func headerHintWidth(t *styles.Styles, detailsOpen bool) int {
	keystroke := t.Header.Keystroke.Render("ctrl+d")
	tip := t.Header.KeystrokeTip.Render(" open ")
	if detailsOpen {
		tip = t.Header.KeystrokeTip.Render(" close")
	}
	return lipgloss.Width(keystroke) + lipgloss.Width(tip)
}

// renderHeaderDetails renders the details section of the header. It returns
// the hint's cell offset from the start of the section, or -1 when the hint
// was truncated away.
func renderHeaderDetails(
	com *common.Common,
	session *session.Session,
	detailsOpen bool,
	hintHovered bool,
	availWidth int,
	gitBranch string,
) (string, int) {
	t := com.Styles

	// Context usage is the agent's to report; ACP has no context-window
	// advertisement, so the header omits a percentage instead of inventing
	// one.
	const keystroke = "ctrl+d"
	keyStyle := t.Header.Keystroke
	tipStyle := t.Header.KeystrokeTip
	if hintHovered {
		keyStyle = keyStyle.Underline(true)
		tipStyle = tipStyle.Underline(true)
	}
	tip := " open "
	if detailsOpen {
		tip = " close"
	}
	hint := keyStyle.Render(keystroke) + tipStyle.Render(tip)

	dot := t.Header.Separator.Render(" • ")
	metadata := dot + hint

	const dirTrimLimit = 4
	workingDir := com.Workspace.WorkingDir()
	cwd := t.Header.WorkingDir.Render(fsext.DirTrim(fsext.PrettyPath(workingDir), dirTrimLimit))

	if gitBranch != "" {
		// Reserve space for the separator between branch and path and
		// at least some of the path.
		branchSep := " "
		metadataWidth := lipgloss.Width(metadata)
		maxBranchWidth := max(0, availWidth-metadataWidth-lipgloss.Width(cwd)-lipgloss.Width(branchSep))
		if maxBranchWidth > 0 {
			truncBranch := ansi.Truncate(gitBranch, maxBranchWidth, "…")
			cwd = t.Header.GitBranch.Render(truncBranch) + branchSep + cwd
		}
	}

	result := cwd + metadata
	fullWidth := lipgloss.Width(result)
	avail := max(0, availWidth)
	result = ansi.Truncate(result, avail, "…")
	if fullWidth > avail {
		return result, -1
	}
	return result, fullWidth - lipgloss.Width(hint)
}
