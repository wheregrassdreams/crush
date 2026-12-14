package chat

import (
	"encoding/xml"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/common"
	fimage "github.com/charmbracelet/crush/internal/ui/image"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	"github.com/charmbracelet/crush/internal/ui/styles"
)

// skillInvocation represents the XML structure for a loaded skill.
type skillInvocation struct {
	Name         string `xml:"name"`
	Description  string `xml:"description"`
	Location     string `xml:"location"`
	Instructions string `xml:"instructions"`
}

// UserMessageItem represents a user message in the chat UI.
type UserMessageItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	attachments  *attachments.Renderer
	message      *message.Message
	sty          *styles.Styles
	imageSupport *fimage.ImageSupport
	imageRegions []ImageRegion
	imageHover   int
	// bodyRender records the body render the source map is built from.
	// sourceMap caches the mapping; it is built lazily on copy so streaming
	// never pays for it.
	bodyRender   sourceMapKey
	sourceMap    *sourcemap.Map
	sourceMapFor sourceMapKey
	sourceMapOK  bool
	// hovered is the pointer-hover state. It shares the focused prefix
	// geometry, so highlighting a card does not change its size.
	hovered bool
}

// newAttachmentRenderer builds the renderer user messages use to draw their
// attachments.
func newAttachmentRenderer(sty *styles.Styles) *attachments.Renderer {
	return attachments.NewRenderer(sty.Attachments)
}

// NewUserMessageItem creates a new UserMessageItem.
func NewUserMessageItem(sty *styles.Styles, message *message.Message, attachments *attachments.Renderer, opts ...ItemOptions) MessageItem {
	v := list.NewVersioned()
	m := &UserMessageItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        &cachedMessageItem{},
		focusableMessageItem:     newFocusableMessageItem(v),
		attachments:              attachments,
		message:                  message,
		sty:                      sty,
		imageHover:               -1,
	}
	for _, opt := range opts {
		if opt.ImageSupport != nil {
			m.imageSupport = opt.ImageSupport
		}
	}
	return m
}

// SetHovered implements [Hoverable]. The hovered card gets the same
// left-accent geometry as the focused one, so it does not reflow.
func (m *UserMessageItem) SetHovered(hovered bool) bool {
	if m.hovered == hovered {
		return false
	}
	m.hovered = hovered
	m.Bump()
	return true
}

// HoverInfo implements [Hoverable]. A message has no tooltip: the accent is
// the whole affordance, and a tooltip on every message would be noise.
func (m *UserMessageItem) HoverInfo() HoverInfo { return HoverInfo{} }

var _ Hoverable = (*UserMessageItem)(nil)

// Message returns the message the item renders.
func (m *UserMessageItem) Message() *message.Message {
	return m.message
}

// SelectionSourceMap implements [SelectionSourceMapper]. The prompt body is
// rendered as markdown with newlines preserved, so every source line is a flow
// and copied prose keeps the user's line breaks.
func (m *UserMessageItem) SelectionSourceMap() *sourcemap.Map {
	key := m.bodyRender
	if m.message == nil || !m.sourceMapOK || key.out == "" || key.src == "" || key.width <= 0 {
		return nil
	}
	if m.sourceMap != nil && m.sourceMapFor == key {
		return m.sourceMap
	}
	renderer := common.UserMarkdownRenderer(m.sty, key.width)
	mu := common.LockMarkdownRenderer(renderer)
	mu.Lock()
	mapped := common.BuildMarkdownSourceMap(renderer, key.src, key.out, true)
	mu.Unlock()
	if mapped == nil {
		return nil
	}
	m.sourceMap = mapped
	m.sourceMapFor = key
	return mapped
}

// clearCache drops the render cache and the source map built from it.
func (m *UserMessageItem) clearCache() {
	m.cachedMessageItem.clearCache()
	m.bodyRender = sourceMapKey{}
	m.sourceMap = nil
	m.sourceMapFor = sourceMapKey{}
	m.sourceMapOK = false
}

// BlockText implements [BlockCopyable]. Attachments are not copied: their
// binary payload has no useful text form, and an image-only prompt returns
// an empty string so the menu omits copy actions.
func (m *UserMessageItem) BlockText() string {
	if m.message == nil {
		return ""
	}
	return m.message.Content().Text
}

// RawRender implements [MessageItem].
func (m *UserMessageItem) RawRender(width int) string {
	cappedWidth := cappedMessageWidth(width)

	content, height, ok := m.getCachedRender(cappedWidth)
	// cache hit
	if ok {
		return m.renderHighlighted(content, cappedWidth, height)
	}

	msgContent := strings.TrimSpace(m.message.Content().Text)

	// Check if this is a skill invocation (loaded_skill XML)
	if strings.HasPrefix(msgContent, "<loaded_skill>") {
		content = m.renderSkillInvocation(msgContent, cappedWidth)
		height = lipgloss.Height(content)
		m.bodyRender = sourceMapKey{}
		m.sourceMap, m.sourceMapFor, m.sourceMapOK = nil, sourceMapKey{}, false
		m.setCachedRender(content, cappedWidth, height)
		return m.renderHighlighted(content, cappedWidth, height)
	}

	renderer := common.UserMarkdownRenderer(m.sty, cappedWidth)
	mu := common.LockMarkdownRenderer(renderer)

	mu.Lock()
	result, err := renderer.Render(msgContent)
	mu.Unlock()

	if err != nil {
		content = msgContent
	} else {
		content = strings.TrimSuffix(result, "\n")
	}

	// Record what the source map must be built from. Attachments are
	// appended below and intentionally left unmapped.
	m.sourceMap = nil
	m.sourceMapFor = sourceMapKey{}
	m.sourceMapOK = err == nil
	m.bodyRender = sourceMapKey{out: content, src: msgContent, width: cappedWidth}

	m.imageRegions = m.imageRegions[:0]
	if len(m.message.BinaryContent()) > 0 {
		if m.attachments != nil {
			m.attachments.SetImageSupport(m.imageSupport)
		}
		attachmentsStr := m.renderAttachments(cappedWidth)
		offset := 0
		if content != "" {
			offset = lipgloss.Height(content) + 1
		}
		m.recordImageRegions(offset)
		if content == "" {
			content = attachmentsStr
		} else {
			content = strings.Join([]string{content, "", attachmentsStr}, "\n")
		}
	}

	height = lipgloss.Height(content)
	m.setCachedRender(content, cappedWidth, height)
	return m.renderHighlighted(content, cappedWidth, height)
}

// renderSkillInvocation renders a loaded_skill XML as a special UI element.
func (m *UserMessageItem) renderSkillInvocation(content string, width int) string {
	var skill skillInvocation
	if err := xml.Unmarshal([]byte(content), &skill); err != nil {
		// If parsing fails, just render as markdown
		renderer := common.UserMarkdownRenderer(m.sty, width)
		mu := common.LockMarkdownRenderer(renderer)

		mu.Lock()
		result, err := renderer.Render(content)
		mu.Unlock()

		if err != nil {
			return content
		}
		return strings.TrimSuffix(result, "\n")
	}

	return toolOutputSkillContent(m.sty, skill.Name, skill.Description)
}

// Render implements MessageItem.
func (m *UserMessageItem) Render(width int) string {
	// Bypass the prefix cache while a highlight range is active so
	// selection drags reflect immediately without invalidating the
	// cache. Highlight changes are intentionally applied "above" the
	// prefix cache.
	useCache := !m.isHighlighted()
	var key uint64
	if m.focused {
		key |= 1
	}
	if m.hovered {
		key |= 2
	}
	if useCache {
		if cached, ok := m.getCachedPrefixedRender(width, key); ok {
			return cached
		}
	}
	var prefix string
	switch {
	case m.focused:
		prefix = m.sty.Messages.UserFocused.Render()
	case m.hovered:
		prefix = m.sty.Messages.UserHovered.Render()
	default:
		prefix = m.sty.Messages.UserBlurred.Render()
	}
	lines := strings.Split(m.RawRender(width), "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	out := strings.Join(lines, "\n")
	if useCache {
		m.setCachedPrefixedRender(out, width, key)
	}
	return out
}

// ID implements MessageItem.
func (m *UserMessageItem) ID() string {
	return m.message.ID
}

// renderAttachments renders attachments, including image thumbnails. This
// message is already posted, so the attachment can't be removed; don't
// render the remove button.
func (m *UserMessageItem) renderAttachments(width int) string {
	if m.attachments == nil {
		return ""
	}
	return m.attachments.Render(m.attachmentList(), false, false, width)
}

// attachmentList converts the message's binary parts into the attachment
// shape the shared renderer draws, keeping the payload for thumbnails.
func (m *UserMessageItem) attachmentList() []message.Attachment {
	parts := m.message.BinaryContent()
	out := make([]message.Attachment, 0, len(parts))
	for _, part := range parts {
		name := previewName(part)
		if name == "" {
			name = part.Path
		}
		out = append(out, message.Attachment{
			FilePath: part.Path,
			FileName: name,
			MimeType: part.MIMEType,
			Content:  part.Data,
		})
	}
	return out
}

// recordImageRegions maps the renderer's thumbnail rectangles into message
// lines. offset is the line the attachments block starts on.
func (m *UserMessageItem) recordImageRegions(offset int) {
	if m.attachments == nil {
		return
	}
	for _, bounds := range m.attachments.ImageBounds() {
		m.imageRegions = append(m.imageRegions, ImageRegion{
			Index: bounds.Index,
			Line:  offset + bounds.Y0,
			Col:   bounds.X0,
			Cols:  bounds.X1 - bounds.X0,
			Rows:  bounds.Y1 - bounds.Y0,
		})
	}
}

// ImageAt returns the image part index at the given raw-render coordinates.
func (m *UserMessageItem) ImageAt(x, y int) (int, bool) {
	for _, region := range m.imageRegions {
		if y >= region.Line && y < region.Line+max(1, region.Rows) &&
			x >= region.Col && x < region.Col+region.Cols {
			return region.Index, true
		}
	}
	return 0, false
}

// PreviewImages returns the message's images for the preview overlay.
func (m *UserMessageItem) PreviewImages() []fimage.Preview {
	return previewImagesOf(m.message.BinaryContent())
}

// ImageHoverInfo implements [ImageHoverable].
func (m *UserMessageItem) ImageHoverInfo(index int) HoverInfo {
	return imageHoverInfo(index, m.PreviewImages())
}

// SetImageHovered implements [ImageHoverable].
func (m *UserMessageItem) SetImageHovered(index int) bool {
	if m.imageHover == index {
		return false
	}
	m.imageHover = index
	return true
}

// ImageCmds implements [ImageTransmitter], uploading the thumbnails the
// renderer laid out.
func (m *UserMessageItem) ImageCmds(int) []tea.Cmd {
	if m.attachments == nil {
		return nil
	}
	return m.attachments.ImageCmds()
}

// HasPendingImages reports whether this message has thumbnails that have not
// been laid out yet, so the UI can schedule one follow-up frame.
func (m *UserMessageItem) HasPendingImages() bool {
	if m.attachments == nil || m.imageSupport == nil || !m.imageSupport.Graphics {
		return false
	}
	return len(m.message.BinaryContent()) > 0 &&
		m.attachments.HasPendingImages(m.attachmentList())
}

// HandleKeyEvent implements KeyEventHandler.
func (m *UserMessageItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	if k := key.String(); k == "c" || k == "y" {
		text := m.message.Content().Text
		return true, common.CopyToClipboard(text, "Message copied to clipboard")
	}
	return false, nil
}
