package model

import (
	"image"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// attachmentDisplayName returns the full basename of an attachment for its
// tooltip. The chip truncates long names, so the tooltip is where the whole
// filename stays readable.
func attachmentDisplayName(att message.Attachment) string {
	for _, candidate := range []string{att.FileName, att.FilePath} {
		if candidate == "" {
			continue
		}
		if name := filepath.Base(candidate); name != "" && name != "." && name != "/" {
			return name
		}
	}
	return "Attachment"
}

// attachmentTooltipPath returns the path line when it adds information
// beyond the basename already shown on the title line.
func attachmentTooltipPath(att message.Attachment, name string) string {
	if att.FilePath == "" || att.FilePath == name || att.FilePath == att.FileName {
		return ""
	}
	return att.FilePath
}

// attachmentTooltipMeta returns the media type and payload size line.
func attachmentTooltipMeta(att message.Attachment) string {
	var parts []string
	if att.MimeType != "" {
		parts = append(parts, att.MimeType)
	}
	if len(att.Content) > 0 {
		parts = append(parts, fimage.FormatBytes(len(att.Content)))
	}
	return strings.Join(parts, " · ")
}

// attachmentTooltip builds the styled hover tooltip for one attachment chip
// using the shared tooltip styles and width budget of the transcript
// tooltip. It reports false when the available width is too narrow.
func (m *UI) attachmentTooltip(att message.Attachment, maxWidth int) (string, bool) {
	if maxWidth <= 0 {
		return "", false
	}
	sty := m.com.Styles
	frameWidth := sty.Tool.Tooltip.GetHorizontalFrameSize()
	contentWidth := min(maxWidth-frameWidth, 64)
	if contentWidth < 8 {
		return "", false
	}
	truncate := func(s string) string {
		return ansi.Truncate(s, contentWidth, "…")
	}

	name := attachmentDisplayName(att)
	lines := []string{sty.Tool.TooltipName.Render(truncate(name))}
	if path := attachmentTooltipPath(att, name); path != "" {
		lines = append(lines, sty.Tool.TooltipParam.Render(truncate(path)))
	}
	if meta := attachmentTooltipMeta(att); meta != "" {
		lines = append(lines, sty.Tool.TooltipMeta.Render(truncate(meta)))
	}
	box := sty.Tool.Tooltip.Render(strings.Join(lines, "\n"))
	if lipgloss.Width(box) > maxWidth {
		return "", false
	}
	return box, true
}

// drawComposerAttachmentTooltip paints the hovered attachment chip's
// tooltip near the pointer, clamped to the screen and skipped while an
// overlay owns the frame.
func (m *UI) drawComposerAttachmentTooltip(scr uv.Screen) {
	if m.attachments == nil || m.activeInline != nil || m.dialog.HasDialogs() {
		return
	}
	att, ok := m.attachments.HoveredAttachment()
	if !ok {
		return
	}
	area := scr.Bounds()
	tip, ok := m.attachmentTooltip(att, area.Dx())
	if !ok {
		return
	}
	w, h := lipgloss.Width(tip), lipgloss.Height(tip)
	if w > area.Dx() || h > area.Dy() {
		return
	}
	cursor := m.attachmentsHoverPoint
	if !m.attachmentsHoverSet {
		if rect := m.composerAttachmentsRect(); !rect.Empty() {
			cursor = rect.Min
		}
	}
	origin := tooltipOrigin(cursor, w, h, area)
	uv.NewStyledString(tip).Draw(scr, image.Rect(origin.X, origin.Y, origin.X+w, origin.Y+h))
}
