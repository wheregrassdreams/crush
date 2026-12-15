package chat

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/ui/anim"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// CompactionStatus mirrors the lifecycle states of an agent-initiated
// context compaction.
type CompactionStatus string

const (
	// CompactionInProgress means the agent is still compacting.
	CompactionInProgress CompactionStatus = "in_progress"
	// CompactionCompleted means the agent finished compacting.
	CompactionCompleted CompactionStatus = "completed"
	// CompactionFailed means compaction ended unsuccessfully.
	CompactionFailed CompactionStatus = "failed"
	// CompactionCancelled means compaction was cancelled.
	CompactionCancelled CompactionStatus = "cancelled"
)

// CompactionData is the frontend-facing state of one compaction. It carries
// no presentation decisions beyond the plain summary and error text the
// workspace reported.
type CompactionData struct {
	ID      string
	Status  CompactionStatus
	Summary string
	Error   string
}

// CompactionItemID returns the stable transcript ID for a compaction. Using
// the agent-owned ID keeps the card in place across status updates.
func CompactionItemID(id string) string {
	return "compaction:" + id
}

// CompactionItem renders one agent-initiated compaction in the transcript.
// It is a local presentation of session/update state, not a message: it is
// never stored and its summary is not sent back to the agent.
type CompactionItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	id       string
	data     CompactionData
	expanded bool
	sty      *styles.Styles
	anim     *anim.Anim
}

var (
	_ MessageItem         = (*CompactionItem)(nil)
	_ Expandable          = (*CompactionItem)(nil)
	_ BlockExpandState    = (*CompactionItem)(nil)
	_ Animatable          = (*CompactionItem)(nil)
	_ list.Highlightable  = (*CompactionItem)(nil)
	_ list.MouseClickable = (*CompactionItem)(nil)
)

// NewCompactionItem creates the transcript card for one compaction.
func NewCompactionItem(sty *styles.Styles, data CompactionData) *CompactionItem {
	v := list.NewVersioned()
	item := &CompactionItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        &cachedMessageItem{},
		focusableMessageItem:     newFocusableMessageItem(v),
		id:                       CompactionItemID(data.ID),
		sty:                      sty,
	}
	item.Update(data)
	return item
}

// ID implements [MessageItem].
func (c *CompactionItem) ID() string { return c.id }

// Update replaces the card's state. It reports whether anything changed.
func (c *CompactionItem) Update(data CompactionData) bool {
	if c.data == data {
		return false
	}
	c.data = data
	if data.Status == CompactionInProgress && c.anim == nil {
		c.anim = anim.New(anim.Settings{
			ID:          c.id,
			Label:       "Compacting context",
			LabelColor:  c.sty.WorkingLabelColor,
			GradColorA:  c.sty.WorkingGradFromColor,
			GradColorB:  c.sty.WorkingGradToColor,
			NoScramble:  true,
			CycleColors: true,
		})
	}
	if data.Status != CompactionInProgress {
		c.anim = nil
	}
	if data.Status != CompactionCompleted || strings.TrimSpace(data.Summary) == "" {
		c.expanded = false
	}
	c.clearCache()
	c.Bump()
	return true
}

// Data returns the state the card currently shows.
func (c *CompactionItem) Data() CompactionData { return c.data }

// Spinning implements [Animatable].
func (c *CompactionItem) Spinning() bool {
	return c.data.Status == CompactionInProgress
}

// restyleAnim implements [animRestyler].
func (c *CompactionItem) restyleAnim() {
	if c.anim == nil {
		return
	}
	c.anim.SetColors(c.sty.WorkingLabelColor, c.sty.WorkingGradFromColor, c.sty.WorkingGradToColor, nil)
}

// Advance implements [Animatable].
func (c *CompactionItem) Advance() bool {
	if !c.Spinning() || c.anim == nil || !c.anim.Advance() {
		return false
	}
	c.Bump()
	return true
}

// CanExpand implements [BlockExpandState]. Only a completed compaction with
// summary text has a body worth collapsing.
func (c *CompactionItem) CanExpand() bool {
	return c.data.Status == CompactionCompleted && strings.TrimSpace(c.data.Summary) != ""
}

// Expanded implements [BlockExpandState].
func (c *CompactionItem) Expanded() bool { return c.expanded }

// ToggleExpanded implements [Expandable].
func (c *CompactionItem) ToggleExpanded() bool {
	if !c.CanExpand() {
		return false
	}
	c.expanded = !c.expanded
	c.clearCache()
	c.Bump()
	return c.expanded
}

// HandleMouseClick implements [list.MouseClickable] so a single click on the
// card toggles its summary without hijacking drag selection.
func (c *CompactionItem) HandleMouseClick(btn ansi.MouseButton, _, _ int) bool {
	return btn == ansi.MouseLeft
}

// BlockText implements [BlockCopyable]. The summary is the useful text; the
// failure details are the fallback so a failed compaction still copies.
func (c *CompactionItem) BlockText() string {
	if summary := strings.TrimSpace(c.data.Summary); summary != "" {
		return summary
	}
	if details := strings.TrimSpace(c.data.Error); details != "" {
		return details
	}
	switch c.data.Status {
	case CompactionInProgress:
		return "Compacting context…"
	case CompactionCompleted:
		return "Context compacted"
	case CompactionFailed:
		return "Context compaction failed"
	case CompactionCancelled:
		return "Context compaction cancelled"
	default:
		return ""
	}
}

// RawRender implements [list.RawRenderable].
func (c *CompactionItem) RawRender(width int) string {
	content, _, ok := c.getCachedRender(width)
	// Bypass the render cache while spinning: a spinner frame is
	// frame-dependent, and the per-item cache is invisible to Advance().
	if !ok || c.Spinning() {
		content = c.render(width)
		c.setCachedRender(content, width, lipgloss.Height(content))
	}
	return content
}

// Render implements [list.Item]. It indents every line with the same left
// bar as a shell card and applies selection highlighting.
func (c *CompactionItem) Render(width int) string {
	innerWidth := max(0, width-MessageLeftPaddingTotal)
	content := c.RawRender(innerWidth)

	prefix := c.sty.Messages.ShellBarBlurred.Render()
	if c.focused {
		prefix = c.sty.Messages.ShellBarFocused.Render()
	}
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	out := strings.Join(lines, "\n")
	return c.renderHighlighted(out, width, lipgloss.Height(out))
}

// render builds the unstyled-prefix card body.
func (c *CompactionItem) render(width int) string {
	switch c.data.Status {
	case CompactionInProgress:
		if c.anim != nil {
			return strings.TrimSpace(c.anim.Render())
		}
		return c.sty.Tool.NameNormal.Render("Compacting context…")
	case CompactionFailed:
		return c.renderOutcome("FAILED", "Context compaction failed", c.data.Error, width)
	case CompactionCancelled:
		return c.renderOutcome("CANCELLED", "Context compaction cancelled", c.data.Error, width)
	default:
		return c.renderCompleted(width)
	}
}

// renderCompleted renders the completed header plus the summary, which is
// collapsed by default and expands to a markdown rendering.
func (c *CompactionItem) renderCompleted(width int) string {
	header := c.sty.Tool.NameNormal.Render("Context compacted")
	summary := strings.TrimSpace(c.data.Summary)
	if summary == "" {
		return header
	}
	lines := strings.Count(summary, "\n") + 1
	if !c.expanded {
		hint := fmt.Sprintf("Summary · %d lines · click or space to expand", lines)
		return header + "\n" + c.sty.Tool.Description.Render(hint)
	}
	bodyWidth := max(1, width-2)
	renderer := common.MarkdownRenderer(c.sty, bodyWidth)
	mu := common.LockMarkdownRenderer(renderer)
	mu.Lock()
	rendered, err := renderer.Render(summary)
	mu.Unlock()
	if err != nil {
		rendered = summary
	}
	body := c.sty.Tool.Body.Width(width).Render(strings.TrimSpace(rendered))
	return header + "\n" + body + "\n" + c.sty.Tool.Description.Render("click or space to collapse")
}

// renderOutcome renders a failed or cancelled compaction with its details.
func (c *CompactionItem) renderOutcome(tag, title, details string, width int) string {
	tagText := c.sty.Messages.ErrorTag.Render(tag)
	truncated := ansi.Truncate(title, width-2-lipgloss.Width(tagText), "...")
	header := fmt.Sprintf("%s %s", tagText, c.sty.Messages.ErrorTitle.Render(truncated))
	details = strings.TrimSpace(details)
	if details == "" {
		return header
	}
	return header + "\n\n" + c.sty.Messages.ErrorDetails.Width(max(1, width-2)).Render(details)
}
