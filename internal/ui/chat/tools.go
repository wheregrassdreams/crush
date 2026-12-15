package chat

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/tree"
	"github.com/charmbracelet/crush/internal/diff"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/stringext"
	tools "github.com/charmbracelet/crush/internal/toolmeta"
	"github.com/charmbracelet/crush/internal/ui/anim"
	"github.com/charmbracelet/crush/internal/ui/common"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/sourcemap"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

// responseContextHeight limits the number of lines displayed in tool output.
const responseContextHeight = 10

// toolBodyLeftPaddingTotal represents the padding that should be applied to each tool body
const toolBodyLeftPaddingTotal = 2

// collapsedMaxLines returns the number of lines to display when content
// is collapsed. If collapsing would hide only a single line, all lines
// are shown instead.
func collapsedMaxLines(totalLines int) int {
	if totalLines <= responseContextHeight+1 {
		return totalLines
	}
	return responseContextHeight
}

// ToolStatus represents the current state of a tool call.
type ToolStatus int

const (
	ToolStatusAwaitingPermission ToolStatus = iota
	ToolStatusRunning
	ToolStatusSuccess
	ToolStatusError
	ToolStatusCanceled
)

// shouldAutoExpandTool reports whether a tool card should open on its own
// when the call reaches status. A failed call expands so the output behind
// its error tag is visible; successful and running calls stay collapsed.
// Read-only calls (view, glob, grep, ls, sourcegraph) never expand by
// themselves, even when they fail: a read that misses is routine while
// exploring a codebase, and its error is short enough to read under the tag.
// The user can always expand a card by hand.
func shouldAutoExpandTool(name string, status ToolStatus) bool {
	if status != ToolStatusError {
		return false
	}
	return !isReadTool(name)
}

// isReadTool reports whether name is a read-only lookup tool, the calls the
// transcript makes constantly while reading a codebase.
func isReadTool(name string) bool {
	switch name {
	case tools.ViewToolName, tools.GlobToolName, tools.GrepToolName,
		tools.LSToolName, tools.SourcegraphToolName:
		return true
	default:
		return false
	}
}

// ToolMessageItem represents a tool call message in the chat UI.
type ToolMessageItem interface {
	MessageItem

	ToolCall() message.ToolCall
	SetToolCall(tc message.ToolCall)
	Result() *message.ToolResult
	SetResult(res *message.ToolResult)
	MessageID() string
	SetMessageID(id string)
	SetStatus(status ToolStatus)
	Status() ToolStatus
}

// Compactable is an interface for tool items that can render in a compacted mode.
// When compact mode is enabled, tools render as a compact single-line header.
type Compactable interface {
	SetCompact(compact bool)
}

// SpinningState contains the state passed to SpinningFunc for custom spinning logic.
type SpinningState struct {
	ToolCall message.ToolCall
	Result   *message.ToolResult
	Status   ToolStatus
}

// IsCanceled returns true if the tool status is canceled.
func (s *SpinningState) IsCanceled() bool {
	return s.Status == ToolStatusCanceled
}

// HasResult returns true if the result is not nil.
func (s *SpinningState) HasResult() bool {
	return s.Result != nil
}

// SpinningFunc is a function type for custom spinning logic.
// Returns true if the tool should show the spinning animation.
type SpinningFunc func(state SpinningState) bool

// DefaultToolRenderContext implements the default [ToolRenderer] interface.
type DefaultToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (d *DefaultToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	return "TODO: Implement Tool Renderer For: " + opts.ToolCall.Name
}

// ToolRenderOpts contains the data needed to render a tool call.
type ToolRenderOpts struct {
	ToolCall        message.ToolCall
	Result          *message.ToolResult
	Anim            *anim.Anim
	ExpandedContent bool
	Compact         bool
	IsSpinning      bool
	Status          ToolStatus
	// Elapsed is how long the call has run, or zero when that is unknown.
	Elapsed time.Duration
	// LiveOutput is output streamed while the tool runs, shown instead of
	// the result until the tool finishes.
	LiveOutput string
	// Hovered reports whether the card is under the mouse pointer, so the
	// renderer can accent its title.
	Hovered bool
	// MarkTruncated reports that the render hid content behind an expand
	// affordance. Renderers call it whenever they emit a truncation
	// hint. The item resets it before each render, so a stale flag from
	// a different width cannot keep a card expandable.
	MarkTruncated func()
	// sourceMapFn, when set by a renderer, lazily builds the row-to-source
	// mapping for this render when a selection needs exact source spans.
	sourceMapFn func() *sourcemap.Map
}

// noteTruncated records that the current render hid content. It is a
// no-op when no reporter is attached, which keeps the render helpers
// usable on their own.
func (o *ToolRenderOpts) noteTruncated() {
	if o != nil && o.MarkTruncated != nil {
		o.MarkTruncated()
	}
}

// setSourceMap records a lazy builder for the current render's row-to-source
// mapping. The item invokes it at most once, when a selection begins.
func (o *ToolRenderOpts) setSourceMap(fn func() *sourcemap.Map) {
	if o != nil {
		o.sourceMapFn = fn
	}
}

// IsStreamingInput reports whether the model is still writing the call's
// arguments, so there is no complete input to show yet.
func (o *ToolRenderOpts) IsStreamingInput() bool {
	return !o.ToolCall.Finished && !o.IsCanceled()
}

// IsCanceled returns true if the tool status is canceled.
func (o *ToolRenderOpts) IsCanceled() bool {
	return o.Status == ToolStatusCanceled
}

// HasResult returns true if the result is not nil.
func (o *ToolRenderOpts) HasResult() bool {
	return o.Result != nil
}

// HasEmptyResult returns true if the result is nil or has empty content.
func (o *ToolRenderOpts) HasEmptyResult() bool {
	return o.Result == nil || o.Result.Content == ""
}

// ToolRenderer represents an interface for rendering tool calls.
type ToolRenderer interface {
	RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string
}

// ToolRendererFunc is a function type that implements the [ToolRenderer] interface.
type ToolRendererFunc func(sty *styles.Styles, width int, opts *ToolRenderOpts) string

// RenderTool implements the ToolRenderer interface.
func (f ToolRendererFunc) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	return f(sty, width, opts)
}

// baseToolMessageItem represents a tool call message that can be displayed in the UI.
type baseToolMessageItem struct {
	*list.Versioned
	*highlightableMessageItem
	*cachedMessageItem
	*focusableMessageItem

	toolRenderer ToolRenderer
	toolCall     message.ToolCall
	result       *message.ToolResult
	messageID    string
	status       ToolStatus
	// we use this so we can efficiently cache
	// tools that have a capped width (e.x bash.. and others)
	hasCappedWidth bool
	// isCompact indicates this tool should render in compact mode.
	isCompact bool
	// spinningFunc overrides the default: spin until a result or cancel.
	spinningFunc SpinningFunc
	// liveOutput is output streamed while the tool runs. It is display
	// only and is cleared once the result arrives.
	liveOutput string

	sty             *styles.Styles
	anim            *anim.Anim
	expandedContent bool
	// truncated records whether the last render hid content behind the
	// expand affordance. It is recomputed on every render and is what
	// makes CanExpand truthful for cards whose output already fits.
	truncated bool
	// userToggledExpand records that the user chose this card's expansion
	// state. Once set, a later error result never expands it again.
	userToggledExpand bool
	// hovered marks the card under the pointer. It changes only the
	// prefixed render, never the layout.
	hovered bool
	// hoverSummary caches the name and primary parameter shown in the
	// tooltip. It is computed once per tool call and invalidated when the
	// call changes.
	hoverSummary *toolHoverSummary
	// sourceMapFn is the lazy row-to-source mapper registered by the last
	// render, and sourceMap caches its result for that render.
	sourceMapFn func() *sourcemap.Map
	sourceMap   *sourcemap.Map
}

// toolHoverSummary is the cached, layout-independent description of a tool
// call used by the hover tooltip.
type toolHoverSummary struct {
	name  string
	param string
}

// LiveOutputItem is implemented by tool items that can show output while
// the tool is still running.
type LiveOutputItem interface {
	SetLiveOutput(output string) bool
}

// SetLiveOutput sets the output to show while the tool runs. It is ignored
// once a result is set or the tool is canceled, and reports whether the
// item changed.
func (t *baseToolMessageItem) SetLiveOutput(output string) bool {
	if t.result != nil || t.status == ToolStatusCanceled || t.liveOutput == output {
		return false
	}
	t.liveOutput = output
	t.clearCache()
	t.Bump()
	return true
}

var _ Expandable = (*baseToolMessageItem)(nil)
var _ Hoverable = (*baseToolMessageItem)(nil)

// newBaseToolMessageItem is the internal constructor for base tool message items.
func newBaseToolMessageItem(
	sty *styles.Styles,
	toolCall message.ToolCall,
	result *message.ToolResult,
	toolRenderer ToolRenderer,
	canceled bool,
) *baseToolMessageItem {
	// we only do full width for diffs (as far as I know)
	hasCappedWidth := toolCall.Name != tools.EditToolName && toolCall.Name != tools.MultiEditToolName

	status := ToolStatusRunning
	if canceled {
		status = ToolStatusCanceled
	}

	v := list.NewVersioned()
	t := &baseToolMessageItem{
		Versioned:                v,
		highlightableMessageItem: defaultHighlighter(sty, v),
		cachedMessageItem:        &cachedMessageItem{},
		focusableMessageItem:     newFocusableMessageItem(v),
		sty:                      sty,
		toolRenderer:             toolRenderer,
		toolCall:                 toolCall,
		result:                   result,
		status:                   status,
		hasCappedWidth:           hasCappedWidth,
	}
	t.anim = anim.New(anim.Settings{
		ID:          toolCall.ID,
		Size:        15,
		GradColorA:  sty.WorkingGradFromColor,
		GradColorB:  sty.WorkingGradToColor,
		LabelColor:  sty.WorkingLabelColor,
		CycleColors: true,
		// Timer on the pending spinner: quick tools (view, grep, edit)
		// show the overall turn time, long-running ones their own
		// elapsed time once it becomes the more useful signal.
		Suffix:      t.spinnerTimer,
		SuffixColor: sty.WorkingTimerColor,
	})

	// A restored or injected failure opens like a live one; the policy does
	// not depend on how the result arrived.
	t.autoExpandOnError()

	return t
}

// NewToolMessageItem creates a new [ToolMessageItem] based on the tool call name.
//
// It returns a specific tool message item type if implemented, otherwise it
// returns a generic tool message item. The messageID is the ID of the assistant
// message containing this tool call.
func NewToolMessageItem(
	sty *styles.Styles,
	messageID string,
	toolCall message.ToolCall,
	result *message.ToolResult,
	canceled bool,
	workingDir string,
) ToolMessageItem {
	var item ToolMessageItem
	switch toolCall.Name {
	case tools.BashToolName:
		item = NewBashToolMessageItem(sty, toolCall, result, canceled, workingDir)
	case tools.JobOutputToolName:
		item = NewJobOutputToolMessageItem(sty, toolCall, result, canceled, workingDir)
	case tools.JobKillToolName:
		item = NewJobKillToolMessageItem(sty, toolCall, result, canceled)
	case tools.ViewToolName:
		item = NewViewToolMessageItem(sty, toolCall, result, canceled)
	case tools.WriteToolName:
		item = NewWriteToolMessageItem(sty, toolCall, result, canceled)
	case tools.EditToolName:
		item = NewEditToolMessageItem(sty, toolCall, result, canceled)
	case tools.MultiEditToolName:
		item = NewMultiEditToolMessageItem(sty, toolCall, result, canceled)
	case tools.GlobToolName:
		item = NewGlobToolMessageItem(sty, toolCall, result, canceled)
	case tools.GrepToolName:
		item = NewGrepToolMessageItem(sty, toolCall, result, canceled)
	case tools.LSToolName:
		item = NewLSToolMessageItem(sty, toolCall, result, canceled)
	case tools.DownloadToolName:
		item = NewDownloadToolMessageItem(sty, toolCall, result, canceled)
	case tools.FetchToolName:
		item = NewFetchToolMessageItem(sty, toolCall, result, canceled)
	case tools.SourcegraphToolName:
		item = NewSourcegraphToolMessageItem(sty, toolCall, result, canceled)
	case tools.WebFetchToolName:
		item = NewWebFetchToolMessageItem(sty, toolCall, result, canceled)
	case tools.WebSearchToolName:
		item = NewWebSearchToolMessageItem(sty, toolCall, result, canceled)
	case tools.TodosToolName, tools.TodoWriteToolName:
		item = NewTodosToolMessageItem(sty, toolCall, result, canceled)
	case tools.QuestionToolName, tools.AskUserQuestionToolName:
		item = NewQuestionToolMessageItem(sty, toolCall, result, canceled)
	default:
		if strings.HasPrefix(toolCall.Name, "mcp_") {
			item = NewMCPToolMessageItem(sty, toolCall, result, canceled)
		} else {
			item = NewGenericToolMessageItem(sty, toolCall, result, canceled)
		}
	}
	item.SetMessageID(messageID)
	return item
}

// SetCompact implements the Compactable interface.
func (t *baseToolMessageItem) SetCompact(compact bool) {
	if t.isCompact == compact {
		return
	}
	t.isCompact = compact
	t.clearCache()
	t.Bump()
}

// ID returns the unique identifier for this tool message item.
func (t *baseToolMessageItem) ID() string {
	return t.toolCall.ID
}

// Spinning implements [Animatable].
func (t *baseToolMessageItem) Spinning() bool {
	return t.isSpinning()
}

// restyleAnim implements [animRestyler].
func (t *baseToolMessageItem) restyleAnim() {
	t.anim.SetColors(t.sty.WorkingLabelColor, t.sty.WorkingGradFromColor, t.sty.WorkingGradToColor, nil)
}

// Advance implements [Animatable].
//
// Bumps the F6 list-cache version so the next draw re-renders this
// item: a spinner frame mutates anim's internal counter, which changes
// the rendered output but is invisible to the per-item caches. Without
// the bump the list cache would serve the previously rendered frame
// indefinitely and the spinner would appear frozen.
func (t *baseToolMessageItem) Advance() bool {
	if !t.isSpinning() || !t.anim.Advance() {
		return false
	}
	t.Bump()
	return true
}

// RawRender implements [MessageItem].
func (t *baseToolMessageItem) RawRender(width int) string {
	toolItemWidth := width - MessageLeftPaddingTotal
	if t.hasCappedWidth {
		toolItemWidth = cappedMessageWidth(width)
	}

	content, height, ok := t.getCachedRender(toolItemWidth)
	// if we are spinning or there is no cache rerender
	if !ok || t.isSpinning() {
		content = t.renderTool(toolItemWidth)

		height = lipgloss.Height(content)
		// cache the rendered content
		t.setCachedRender(content, toolItemWidth, height)
	}

	return t.renderHighlighted(content, toolItemWidth, height)
}

// clearCache drops the cached render and the source map built from it.
func (t *baseToolMessageItem) clearCache() {
	t.cachedMessageItem.clearCache()
	t.sourceMap = nil
	t.sourceMapFn = nil
}

// SelectionSourceMap implements [SelectionSourceMapper]. Tool renderers that
// know how their rows map to source (the Bash command region) register a
// lazy mapper; rows they leave uncovered stay unmapped and selections
// touching them fall back to the rendered-row heuristic.
func (t *baseToolMessageItem) SelectionSourceMap() *sourcemap.Map {
	if t == nil || t.sourceMapFn == nil {
		return nil
	}
	if t.sourceMap != nil {
		return t.sourceMap
	}
	mapped := t.sourceMapFn()
	if mapped == nil {
		return nil
	}
	for len(mapped.Lines) < t.height {
		mapped.Lines = append(mapped.Lines, sourcemap.Line{Kind: sourcemap.Unmapped})
	}
	t.sourceMap = mapped
	return mapped
}

// renderTool renders the call with its tool's renderer, except a call that
// failed before any input was written: its renderer would only say the
// input is invalid, so it gets its name and the real error instead.
func (t *baseToolMessageItem) renderTool(width int) string {
	// The flag describes this render only; reset it before the renderer
	// runs so a wider layout that no longer truncates clears it.
	t.truncated = false
	t.sourceMap = nil
	t.sourceMapFn = nil
	opts := &ToolRenderOpts{
		ToolCall:        t.toolCall,
		Result:          t.result,
		Anim:            t.anim,
		ExpandedContent: t.expandedContent,
		Compact:         t.isCompact,
		IsSpinning:      t.isSpinning(),
		Status:          t.computeStatus(),
		Elapsed:         t.elapsed(),
		LiveOutput:      t.liveOutput,
		Hovered:         t.hovered,
		MarkTruncated:   func() { t.truncated = true },
	}
	if t.result != nil && t.result.IsError && strings.TrimSpace(t.toolCall.Input) == "" {
		width = cappedMessageWidth(width)
		header := toolHeader(t.sty, t.computeStatus(), prettifyToolName(t.toolCall.Name), width, nil)
		if t.isCompact {
			return header
		}
		return joinToolParts(header, toolErrorBlock(t.sty, t.result, width, opts))
	}
	content := t.toolRenderer.RenderTool(t.sty, width, opts)
	t.sourceMapFn = opts.sourceMapFn
	return content
}

// Render renders the tool message item at the given width.
func (t *baseToolMessageItem) Render(width int) string {
	// Cache the prefixed output keyed by (width, prefix variant).
	// Bypass the cache while spinning (RawRender output is
	// frame-dependent) or while a highlight range is active.
	useCache := !t.isSpinning() && !t.isHighlighted()
	var key uint64
	switch {
	case t.isCompact:
		key = 2
	case t.focused:
		key = 1
	case t.hovered:
		key = 3
	default:
		key = 0
	}
	if useCache {
		if cached, ok := t.getCachedPrefixedRender(width, key); ok {
			return cached
		}
	}
	var prefix string
	switch {
	case t.isCompact:
		prefix = t.sty.Messages.ToolCallCompact.Render()
	case t.focused:
		prefix = t.sty.Messages.ToolCallFocused.Render()
	case t.hovered:
		prefix = t.sty.Messages.ToolCallHovered.Render()
	default:
		prefix = t.sty.Messages.ToolCallBlurred.Render()
	}
	lines := strings.Split(t.RawRender(width), "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	out := strings.Join(lines, "\n")
	if !t.isCompact && t.CanExpand() {
		hoverHint, focusedHint := hoverExpandHint, focusedExpandHint
		if t.expandedContent {
			hoverHint, focusedHint = hoverCollapseHint, focusedCollapseHint
		}
		switch {
		case t.hovered:
			out = addFooterHint(t.sty, out, width, hoverHint)
		case t.focused:
			out = addFooterHint(t.sty, out, width, focusedHint)
		}
	}
	if useCache {
		t.setCachedPrefixedRender(out, width, key)
	}
	return out
}

// ToolCall returns the tool call associated with this message item.
func (t *baseToolMessageItem) ToolCall() message.ToolCall {
	return t.toolCall
}

// SetToolCall sets the tool call associated with this message item.
func (t *baseToolMessageItem) SetToolCall(tc message.ToolCall) {
	t.toolCall = tc
	t.hoverSummary = nil
	t.clearCache()
	t.Bump()
}

// elapsed returns how long the call has run, from its recorded start to its
// reply or to now. Zero when either end is unknown.
func (t *baseToolMessageItem) elapsed() time.Duration {
	start, end := t.toolCall.StartedAtMs, time.Now().UnixMilli()
	switch {
	case t.result != nil:
		end = t.result.FinishedAtMs
	case t.status == ToolStatusCanceled:
		end = 0
	}
	if start == 0 || end < start {
		return 0
	}
	return common.ElapsedSince(time.UnixMilli(start), time.UnixMilli(end))
}

// toolTimerOwnTimeThreshold is how long a tool call must run before its
// own elapsed time takes over the pending spinner's timer. Quick tools
// (view, grep, edit) never cross it and keep showing the overall turn
// time, which is the more useful signal for them; long-running ones
// (bash, fetch, sub-agents) switch to their own duration once it starts
// to matter.
const toolTimerOwnTimeThreshold = 10 * time.Second

// spinnerTimer returns the timer text shown next to the pending
// spinner: the overall turn time while the tool is quick, its own
// elapsed time once it has been running long enough to matter. Empty
// when no turn is active and the start time is unknown, so renders of
// restored sessions are unaffected.
func (t *baseToolMessageItem) spinnerTimer() string {
	if d := t.elapsed(); d >= toolTimerOwnTimeThreshold {
		return common.FormatDuration(d)
	}
	return common.CurrentElapsed()
}

// Result returns the tool result associated with this message item, or
// nil while the tool is still running.
func (t *baseToolMessageItem) Result() *message.ToolResult {
	return t.result
}

// SetResult sets the tool result associated with this message item.
func (t *baseToolMessageItem) SetResult(res *message.ToolResult) {
	t.result = res
	if res != nil {
		t.liveOutput = ""
	}
	t.autoExpandOnError()
	t.clearCache()
	t.Bump()
}

// autoExpandOnError opens the card when a terminal error result arrives,
// unless the user already chose its expansion state. Successful, running,
// and canceled calls stay collapsed, as do read-only tools.
func (t *baseToolMessageItem) autoExpandOnError() {
	if t.expandedContent || t.userToggledExpand || t.isCompact {
		return
	}
	if shouldAutoExpandTool(t.toolCall.Name, t.computeStatus()) {
		t.expandedContent = true
	}
}

// MessageID returns the ID of the message containing this tool call.
func (t *baseToolMessageItem) MessageID() string {
	return t.messageID
}

// SetMessageID sets the ID of the message containing this tool call.
// MessageID is metadata only and does not affect the rendered output,
// so we deliberately do not bump the version here.
func (t *baseToolMessageItem) SetMessageID(id string) {
	t.messageID = id
}

// SetStatus sets the tool status.
func (t *baseToolMessageItem) SetStatus(status ToolStatus) {
	if t.status == status {
		return
	}
	t.status = status
	if status == ToolStatusCanceled {
		t.liveOutput = ""
	}
	t.clearCache()
	t.Bump()
}

// Status returns the current tool status, accounting for a result that
// has landed since the status was last set.
func (t *baseToolMessageItem) Status() ToolStatus {
	return t.computeStatus()
}

// computeStatus computes the effective status considering the result.
func (t *baseToolMessageItem) computeStatus() ToolStatus {
	switch {
	case t.result == nil:
		return t.status
	case t.result.IsError && t.status == ToolStatusCanceled:
		return ToolStatusCanceled // an interruption, not a real error
	case t.result.IsError:
		return ToolStatusError
	}
	return ToolStatusSuccess
}

// isSpinning reports whether the tool is still running; Finished only
// means its arguments are complete.
func (t *baseToolMessageItem) isSpinning() bool {
	if t.spinningFunc != nil {
		return t.spinningFunc(SpinningState{
			ToolCall: t.toolCall,
			Result:   t.result,
			Status:   t.status,
		})
	}
	return t.result == nil && t.status != ToolStatusCanceled
}

// SetSpinningFunc sets a custom function to determine if the tool should spin.
func (t *baseToolMessageItem) SetSpinningFunc(fn SpinningFunc) {
	t.spinningFunc = fn
}

// ToggleExpanded toggles the expanded state of the thinking box. Toggling is
// an explicit user choice, so auto-expansion never overrides it afterwards.
func (t *baseToolMessageItem) ToggleExpanded() bool {
	if !t.CanExpand() {
		return t.expandedContent
	}
	t.userToggledExpand = true
	t.expandedContent = !t.expandedContent
	t.clearCache()
	t.Bump()
	return t.expandedContent
}

// HandleMouseClick implements MouseClickable.
func (t *baseToolMessageItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	return btn == ansi.MouseLeft
}

// SetHovered implements [Hoverable]. Hover changes only the card's accent
// and footer hint, so the layout (and the card's width) stays put.
func (t *baseToolMessageItem) SetHovered(hovered bool) bool {
	if t.hovered == hovered {
		return false
	}
	t.hovered = hovered
	// The prefixed render cache is keyed by hover state, but the footer
	// hint is appended after prefixing, so drop both caches to be safe.
	t.clearCache()
	t.Bump()
	return true
}

// HoverInfo implements [Hoverable]. It reuses the summary computed on the
// first hover instead of re-parsing the call's parameters on every pointer
// motion.
func (t *baseToolMessageItem) HoverInfo() HoverInfo {
	summary := t.hover()
	return HoverInfo{
		Title:  summary.name,
		Detail: summary.param,
		Meta:   t.hoverMeta(),
	}
}

// hover returns the cached name and primary parameter for the tooltip.
func (t *baseToolMessageItem) hover() *toolHoverSummary {
	if t.hoverSummary == nil {
		t.hoverSummary = &toolHoverSummary{
			name:  prettifyToolName(t.toolCall.Name),
			param: primaryToolParam(t.toolCall.Input),
		}
	}
	return t.hoverSummary
}

// hoverMeta returns the elapsed time and status line for the tooltip.
func (t *baseToolMessageItem) hoverMeta() string {
	var parts []string
	if d := t.elapsed(); d > 0 {
		parts = append(parts, common.FormatDuration(d))
	}
	if status := hoverStatusText(t.computeStatus()); status != "" {
		parts = append(parts, status)
	}
	return strings.Join(parts, " · ")
}

// hoverStatusText returns the short human-readable status used by the
// hover tooltip.
func hoverStatusText(status ToolStatus) string {
	switch status {
	case ToolStatusAwaitingPermission:
		return "waiting for permission"
	case ToolStatusRunning:
		return "running"
	case ToolStatusSuccess:
		return "done"
	case ToolStatusError:
		return "failed"
	case ToolStatusCanceled:
		return "canceled"
	default:
		return ""
	}
}

// primaryToolParam extracts the most useful single parameter of a tool call
// (a path, command, URL, or pattern) for the hover tooltip. It reuses the
// partial-JSON recovery so a tool whose arguments are still streaming also
// gets a sensible summary.
func primaryToolParam(input string) string {
	if strings.TrimSpace(input) == "" {
		return ""
	}
	fields := partialJSONFields(input)
	for _, key := range []string{
		"file_path", "path", "command", "url", "pattern", "query",
		"description", "name", "prompt",
	} {
		s, ok := fields[key].(string)
		if !ok {
			continue
		}
		s = strings.Join(strings.Fields(s), " ")
		if s != "" {
			return s
		}
	}
	return ""
}

// Expand affordances are appended to the last line of a card's output.
// Keeping them on the existing footer line means hover and message focus
// never change the card's height, so the transcript below does not jump.
const (
	hoverExpandHint     = " · click to expand"
	focusedExpandHint   = " · enter to expand"
	hoverCollapseHint   = " · click to collapse"
	focusedCollapseHint = " · enter to collapse"
)

// addFooterHint appends an affordance to the last line of a rendered card,
// truncating that line if it is too wide. Lines are ANSI-aware.
func addFooterHint(sty *styles.Styles, rendered string, width int, text string) string {
	hint := sty.Tool.HoverHint.Render(text)
	hintWidth := lipgloss.Width(hint)
	if hintWidth >= width || width <= 0 {
		return rendered
	}
	lines := strings.Split(rendered, "\n")
	last := lines[len(lines)-1]
	if lipgloss.Width(last)+hintWidth > width {
		last = ansi.Truncate(last, max(width-hintWidth, 0), "…")
	}
	lines[len(lines)-1] = last + hint
	return strings.Join(lines, "\n")
}

// BlockText implements [BlockCopyable] using the same formatted call and
// result content the c/y copy shortcut uses.
func (t *baseToolMessageItem) BlockText() string {
	if t == nil {
		return ""
	}
	return t.formatToolForCopy()
}

// CanExpand implements [BlockExpandState]. A card toggles only when its
// collapsed render hid content, or when it is already expanded so the
// user can collapse it. A short card whose output fits has nothing to
// expand.
func (t *baseToolMessageItem) CanExpand() bool {
	return t.expandedContent || t.truncated
}

// Expanded implements [BlockExpandState].
func (t *baseToolMessageItem) Expanded() bool {
	return t.expandedContent
}

// HandleKeyEvent implements KeyEventHandler.
func (t *baseToolMessageItem) HandleKeyEvent(key tea.KeyMsg) (bool, tea.Cmd) {
	if k := key.String(); k == "c" || k == "y" {
		text := t.formatToolForCopy()
		return true, common.CopyToClipboard(text, "Tool content copied to clipboard")
	}
	return false, nil
}

// pendingTool renders a tool that is still in progress with an animation.
func pendingTool(sty *styles.Styles, name string, anim *anim.Anim, nested bool) string {
	icon := sty.Tool.IconPending.Render()
	nameStyle := sty.Tool.NameNormal
	if nested {
		nameStyle = sty.Tool.NameNested
	}
	toolName := nameStyle.Render(name)

	var animView string
	if anim != nil {
		animView = anim.Render()
	}

	return fmt.Sprintf("%s %s %s", icon, toolName, animView)
}

// partialJSONStringValue matches the raw remainder of a partial JSON
// object after the decoder stopped, when the value of the pending key
// is an in-flight string, e.g. `: "hel`.
var partialJSONStringValue = regexp.MustCompile(`^\s*:\s*"((?:[^"\\]|\\.)*\\?)$`)

// partialJSONFields extracts every complete top-level scalar field of a
// JSON object that may be cut off mid-stream, e.g. while a tool call
// input is still being streamed. The value currently streaming is also
// recovered as far as it is unambiguous: a string value is included
// while it grows (a cut escape at its end is dropped), while partial
// keys, numbers, booleans, and nested values are omitted. Nested
// objects and arrays are skipped: tool parameter schemas are flat.
func partialJSONFields(input string) map[string]any {
	fields := make(map[string]any)
	dec := json.NewDecoder(strings.NewReader(input))
	var key string
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch v := tok.(type) {
		case json.Delim:
			if v == '{' || v == '[' {
				depth++
			} else {
				depth--
				if depth == 1 {
					// A nested value of the top-level object just closed;
					// drop its dangling key so the next key/value pair stays
					// in sync.
					key = ""
				}
			}
		case string:
			if depth != 1 {
				continue
			}
			if key == "" {
				key = v
			} else {
				fields[key] = v
				key = ""
			}
		default:
			if depth == 1 && key != "" {
				fields[key] = v
				key = ""
			}
		}
	}
	if key != "" && depth == 1 {
		offset := min(int(dec.InputOffset()), len(input))
		if m := partialJSONStringValue.FindStringSubmatch(input[offset:]); m != nil {
			fields[key] = unescapePartialString(m[1])
		}
	}
	return fields
}

// unescapePartialString unescapes a string value cut off mid-stream,
// dropping a trailing incomplete escape such as a lone backslash or a
// short \u sequence. Unescaping is best-effort: the value is a prefix
// of the final one and self-corrects as more input arrives.
func unescapePartialString(s string) string {
	// JSON allows \/ where Go string syntax does not.
	s = strings.ReplaceAll(s, `\/`, `/`)
	for {
		if v, err := strconv.Unquote(`"` + s + `"`); err == nil {
			return v
		}
		idx := strings.LastIndexByte(s, '\\')
		if idx < 0 || len(s)-idx > len(`\uXXXX`) {
			// No escape to trim: the failure is not a cut tail, so the
			// raw prefix is the best display we have.
			return s
		}
		s = s[:idx]
	}
}

// waitingForToolMessage builds the "Waiting for tool response..." label,
// including how long the tool has been running and, when a turn is
// active, the total elapsed turn time.
func waitingForToolMessage(opts *ToolRenderOpts) string {
	msg := "Waiting for tool response"
	if opts.Elapsed > 0 {
		msg += fmt.Sprintf(" for %s", common.FormatDuration(opts.Elapsed))
	}
	if total := common.CurrentElapsed(); total != "" {
		msg += fmt.Sprintf(" (%s total)", total)
	}
	return msg + "..."
}

// toolEarlyStateContent handles error/cancelled/pending states before content rendering.
// Returns the rendered output and true if early state was handled.
func toolEarlyStateContent(sty *styles.Styles, opts *ToolRenderOpts, width int) (string, bool) {
	var msg string
	switch opts.Status {
	case ToolStatusError:
		msg = toolErrorBlock(sty, opts.Result, width, opts)
	case ToolStatusCanceled:
		msg = sty.Tool.StateCancelled.Render("Canceled.")
	case ToolStatusAwaitingPermission:
		msg = sty.Tool.StateWaiting.Render("Requesting permission...") + toolTimerSuffix(sty)
	case ToolStatusRunning:
		msg = sty.Tool.StateWaiting.Render(waitingForToolMessage(opts))
	default:
		return "", false
	}
	return msg, true
}

// toolTimerSuffix renders the live turn timer shown next to tool calls
// that are still in flight. Returns an empty string when no turn is
// active, so renders of persisted sessions are unaffected.
func toolTimerSuffix(sty *styles.Styles) string {
	elapsed := common.CurrentElapsed()
	if elapsed == "" {
		return ""
	}
	return " " + lipgloss.NewStyle().Foreground(sty.WorkingTimerColor).Render(elapsed)
}

// toolErrorContent formats an error message with an ERROR or WARN tag.
func toolErrorContent(sty *styles.Styles, result *message.ToolResult, width int) string {
	if result == nil {
		return ""
	}
	errContent := strings.ReplaceAll(result.Content, "\n", " ")
	if strings.Contains(errContent, "User denied permission") ||
		strings.Contains(errContent, "User cancelled") {
		deniedTag := sty.Tool.WarnTag.Render("WARN")
		deniedTagWidth := lipgloss.Width(deniedTag)
		errContent = ansi.Truncate(errContent, width-deniedTagWidth-3, "…")
		return fmt.Sprintf("%s %s", deniedTag, sty.Tool.WarnMessage.Render(errContent))
	}
	errTag := sty.Tool.ErrorTag.Render("ERROR")
	tagWidth := lipgloss.Width(errTag)
	errContent = ansi.Truncate(errContent, width-tagWidth-3, "…")
	return fmt.Sprintf("%s %s", errTag, sty.Tool.ErrorMessage.Render(errContent))
}

// toolErrorBlock formats a tool error under its ERROR or WARN tag. When
// expanded the whole message wraps with a hanging indent under the tag;
// collapsed it keeps to one line and says how much it hid.
func toolErrorBlock(sty *styles.Styles, result *message.ToolResult, width int, opts *ToolRenderOpts) string {
	if result == nil {
		return ""
	}
	tag, msgStyle := sty.Tool.ErrorTag.Render("ERROR"), sty.Tool.ErrorMessage
	if strings.Contains(result.Content, "User denied permission") ||
		strings.Contains(result.Content, "User cancelled") {
		tag, msgStyle = sty.Tool.WarnTag.Render("WARN"), sty.Tool.WarnMessage
	}
	indent := lipgloss.Width(tag) + 1
	textWidth := max(1, width-indent-2)
	var lines []string
	for _, para := range strings.Split(strings.TrimSpace(result.Content), "\n") {
		lines = append(lines, strings.Split(ansi.Wrap(strings.TrimRight(para, " \t"), textWidth, ""), "\n")...)
	}
	if !opts.ExpandedContent && len(lines) > 1 {
		opts.noteTruncated()
		return toolErrorContent(sty, result, width) + "\n" + sty.Tool.ContentTruncation.
			Width(max(1, width)).
			Render(ansi.Truncate(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-1), max(1, width), "…"))
	}
	pad := strings.Repeat(" ", indent)
	out := make([]string, len(lines))
	for i, ln := range lines {
		lead := pad
		if i == 0 {
			lead = tag + " "
		}
		out[i] = lead + msgStyle.Render(ln)
	}
	return strings.Join(out, "\n")
}

// toolIcon returns the status icon for a tool call.
// toolIcon returns the status icon for a tool call based on its status.
func toolIcon(sty *styles.Styles, status ToolStatus) string {
	switch status {
	case ToolStatusSuccess:
		return sty.Tool.IconSuccess.String()
	case ToolStatusError:
		return sty.Tool.IconError.String()
	case ToolStatusCanceled:
		return sty.Tool.IconCancelled.String()
	default:
		return sty.Tool.IconPending.String()
	}
}

// toolParamList formats tool parameters as "main (key=value, ...)" with truncation.
// When opts.ExpandedContent is true, the output wraps instead of truncating,
// unless the tool is compact (nested in an agent tree), which always truncates.
func toolParamList(sty *styles.Styles, params []string, width int, opts *ToolRenderOpts) string {
	// minSpaceForMainParam is the min space required for the main param
	// if this is less that the value set we will only show the main param nothing else
	const minSpaceForMainParam = 30
	if len(params) == 0 {
		return ""
	}

	mainParam := params[0]

	// Build key=value pairs from remaining params (consecutive key, value pairs).
	var kvPairs []string
	for i := 1; i+1 < len(params); i += 2 {
		if params[i+1] != "" {
			kvPairs = append(kvPairs, fmt.Sprintf("%s=%s", params[i], params[i+1]))
		}
	}

	// Try to include key=value pairs if there's enough space.
	output := mainParam
	if len(kvPairs) > 0 {
		partsStr := strings.Join(kvPairs, ", ")
		if remaining := width - lipgloss.Width(partsStr) - 3; remaining >= minSpaceForMainParam {
			// main param is syntax highlighted so style the param as well
			pairs := sty.Tool.ParamMain.Render(fmt.Sprintf("(%s)", partsStr))
			output = fmt.Sprintf("%s %s", mainParam, pairs)
		}
	}

	// Compact tools are the children of an agent tree, where a wrapped
	// header would push continuation lines past the tree's branch drawing
	// and break the bars. They truncate even when expanded, and stay on one
	// line even when a parameter has newlines of its own.
	if opts != nil && opts.Compact {
		output = strings.ReplaceAll(output, "\n", " ")
	}
	if width >= 0 && (opts == nil || !opts.ExpandedContent || opts.Compact) {
		return sty.Tool.ParamMain.Render(ansi.Truncate(output, width, "…"))
	}
	if opts != nil && opts.ExpandedContent && width > 0 && lipgloss.Width(output) > width {
		// Let Lip Gloss do the wrapping rather than wrapping and styling in
		// separate steps. A parameter is often syntax highlighted, and a
		// wrap falls wherever the width runs out, usually part-way through a
		// coloured token. Lip Gloss carries the colours that are open at the
		// break and re-opens them on the next line, on top of the parameter
		// style. Hard-wrapping first and styling after would emit only the
		// parameter colour there and drop the highlight; styling first and
		// hard-wrapping after would emit nothing there and drop both.
		return capLineWidths(sty.Tool.ParamMain.Width(width).Render(output), width)
	}
	return sty.Tool.ParamMain.Render(output)
}

// capLineWidths holds every line of s to width.
//
// Word wrapping keeps the space it broke on, so a word that ends exactly at
// the edge leaves its line a column wider than the space it was given, and
// the header spills past the pane. The space is invisible and sits before
// the closing reset, out of reach of a plain trim, so the line is cut with
// the escape sequences accounted for.
func capLineWidths(s string, width int) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if lipgloss.Width(line) > width {
			lines[i] = ansi.Truncate(line, width, "")
		}
	}
	return strings.Join(lines, "\n")
}

// toolHeader builds the tool header line: "● ToolName params..."
// When opts.ExpandedContent is true, long parameters wrap instead of truncating.
func toolHeader(sty *styles.Styles, status ToolStatus, name string, width int, opts *ToolRenderOpts, params ...string) string {
	prefix := toolHeaderPrefix(sty, status, name, opts)
	prefixWidth := lipgloss.Width(prefix)
	paramsStr := toolParamList(sty, params, width-prefixWidth, opts)

	// When expanded, toolParamList may return multiple lines. Indent
	// continuation lines to align with the first line's param text.
	if first, rest, found := strings.Cut(paramsStr, "\n"); found {
		return prefix + first + "\n" + indentLines(rest, prefixWidth)
	}
	return prefix + paramsStr
}

// toolHeaderPrefix returns the styled "● ToolName " that leads a tool header.
func toolHeaderPrefix(sty *styles.Styles, status ToolStatus, name string, opts *ToolRenderOpts) string {
	nameStyle := sty.Tool.NameNormal
	switch {
	case opts != nil && opts.Compact:
		nameStyle = sty.Tool.NameNested
	case opts != nil && opts.Hovered:
		nameStyle = sty.Tool.NameHovered
	}
	return fmt.Sprintf("%s %s ", toolIcon(sty, status), nameStyle.Render(name))
}

// indentLines indents every line of s by n spaces.
func indentLines(s string, n int) string {
	indent := strings.Repeat(" ", n)
	return indent + strings.ReplaceAll(s, "\n", "\n"+indent)
}

// toolOutputPlainContent renders plain text with optional expansion support.
func toolOutputPlainContent(sty *styles.Styles, content string, width int, opts *ToolRenderOpts) string {
	return renderPlainToolOutput(sty, content, width, opts, false)
}

func renderPlainToolOutput(sty *styles.Styles, content string, width int, opts *ToolRenderOpts, tail bool) string {
	expanded := opts.ExpandedContent
	content = stringext.NormalizeSpace(content)
	content = common.StripCursorControl(content)
	if tail && content == "" {
		return ""
	}
	content = common.RemapANSI16(content, sty.ANSI)
	lines := strings.Split(content, "\n")

	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines) // Show all
	}

	hidden := max(len(lines)-maxLines, 0)
	if hidden > 0 {
		opts.noteTruncated()
	}
	visible := lines
	if hidden > 0 {
		if tail {
			visible = lines[len(lines)-maxLines:]
		} else {
			visible = lines[:maxLines]
		}
	}

	var out []string
	if tail && !expanded && hidden > 0 {
		out = append(out, sty.Tool.ContentTruncation.
			Width(width).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, hidden)))
	}
	for _, ln := range visible {
		ln = " " + ln
		if lipgloss.Width(ln) > width {
			ln = ansi.Truncate(ln, width, "…")
		}
		out = append(out, sty.Tool.ContentLine.Width(width).Render(ln))
	}
	if !tail && !expanded && hidden > 0 {
		out = append(out, sty.Tool.ContentTruncation.
			Width(width).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, hidden)))
	}

	return strings.Join(out, "\n")
}

// toolOutputCodeContent renders code with syntax highlighting and line numbers.
func toolOutputCodeContent(sty *styles.Styles, path, content string, offset, width int, opts *ToolRenderOpts) string {
	expanded := opts.ExpandedContent
	content = stringext.NormalizeSpace(content)

	lines := strings.Split(content, "\n")
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	// Truncate if needed.
	displayLines := lines
	if len(lines) > maxLines {
		displayLines = lines[:maxLines]
	}

	bg := sty.Tool.ContentCodeBg
	highlighted, _ := common.SyntaxHighlight(sty, strings.Join(displayLines, "\n"), path, bg)
	highlightedLines := strings.Split(highlighted, "\n")

	// Calculate line number width.
	maxLineNumber := len(displayLines) + offset
	maxDigits := getDigits(maxLineNumber)
	numFmt := fmt.Sprintf("%%%dd", maxDigits)

	bodyWidth := width - toolBodyLeftPaddingTotal
	codeWidth := bodyWidth - maxDigits

	var out []string
	for i, ln := range highlightedLines {
		lineNum := sty.Tool.ContentLineNumber.Render(fmt.Sprintf(numFmt, i+1+offset))

		// Truncate accounting for padding that will be added.
		ln = ansi.Truncate(ln, codeWidth-sty.Tool.ContentCodeLine.GetHorizontalPadding(), "…")

		codeLine := sty.Tool.ContentCodeLine.
			Width(codeWidth).
			Render(ln)

		out = append(out, lipgloss.JoinHorizontal(lipgloss.Left, lineNum, codeLine))
	}

	// Add truncation message if needed.
	if len(lines) > maxLines && !expanded {
		opts.noteTruncated()
		out = append(
			out, sty.Tool.ContentCodeTruncation.
				Width(width).
				Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// toolOutputImageContent renders image data with size info.
func toolOutputImageContent(sty *styles.Styles, data, mediaType string) string {
	dataSize := len(data) * 3 / 4
	sizeStr := formatSize(dataSize)

	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Image"),
		sty.Tool.ResourceLoadedIndicator.Render(styles.ArrowRightIcon),
		sty.Tool.MediaType.Render(mediaType),
		sty.Tool.ResourceSize.Render(sizeStr),
	))
}

// toolOutputSkillContent renders a skill loaded indicator.
func toolOutputSkillContent(sty *styles.Styles, name, description string) string {
	return sty.Tool.Body.Render(fmt.Sprintf(
		"%s %s %s %s",
		sty.Tool.ResourceLoadedText.Render("Loaded Skill"),
		sty.Tool.ResourceLoadedIndicator.Render(styles.ArrowRightIcon),
		sty.Tool.ResourceName.Render(name),
		sty.Tool.ResourceSize.Render(description),
	))
}

// getDigits returns the number of digits in a number.
func getDigits(n int) int {
	if n == 0 {
		return 1
	}
	if n < 0 {
		n = -n
	}
	digits := 0
	for n > 0 {
		n /= 10
		digits++
	}
	return digits
}

// formatSize formats byte size into human readable format.
func formatSize(bytes int) string {
	const (
		kb = 1024
		mb = kb * 1024
	)
	switch {
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// toolOutputDiffContent renders a diff between old and new content.
func toolOutputDiffContent(sty *styles.Styles, file, oldContent, newContent string, width int, opts *ToolRenderOpts) string {
	expanded := opts.ExpandedContent
	bodyWidth := width - toolBodyLeftPaddingTotal

	formatter := common.DiffFormatter(sty).
		Before(file, oldContent).
		After(file, newContent).
		Width(bodyWidth)

	// Use split view for wide terminals.
	if width > maxTextWidth {
		formatter = formatter.Split()
	}

	formatted := formatter.String()
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		opts.noteTruncated()
		truncMsg := sty.Tool.DiffTruncation.
			Width(bodyWidth).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines))
		formatted = strings.Join(lines[:maxLines], "\n") + "\n" + truncMsg
	}

	return sty.Tool.Body.Render(formatted)
}

// formatTimeout converts timeout seconds to a duration string (e.g., "30s").
// Returns empty string if timeout is 0.
func formatTimeout(timeout int) string {
	if timeout == 0 {
		return ""
	}
	return fmt.Sprintf("%ds", timeout)
}

// formatNonZero returns string representation of non-zero integers, empty string for zero.
func formatNonZero(value int) string {
	if value == 0 {
		return ""
	}
	return fmt.Sprintf("%d", value)
}

// toolOutputMultiEditDiffContent renders a diff with optional failed edits note.
func toolOutputMultiEditDiffContent(sty *styles.Styles, file string, meta tools.MultiEditResponseMetadata, totalEdits, width int, opts *ToolRenderOpts) string {
	expanded := opts.ExpandedContent
	bodyWidth := width - toolBodyLeftPaddingTotal

	formatter := common.DiffFormatter(sty).
		Before(file, meta.OldContent).
		After(file, meta.NewContent).
		Width(bodyWidth)

	// Use split view for wide terminals.
	if width > maxTextWidth {
		formatter = formatter.Split()
	}

	formatted := formatter.String()
	lines := strings.Split(formatted, "\n")

	// Truncate if needed.
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	if len(lines) > maxLines && !expanded {
		opts.noteTruncated()
		truncMsg := sty.Tool.DiffTruncation.
			Width(bodyWidth).
			Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines))
		formatted = truncMsg + "\n" + strings.Join(lines[:maxLines], "\n")
	}

	// Add failed edits note if any exist.
	if len(meta.EditsFailed) > 0 {
		noteTag := sty.Tool.NoteTag.Render("Note")
		noteMsg := fmt.Sprintf("%d of %d edits succeeded", meta.EditsApplied, totalEdits)
		note := fmt.Sprintf("%s %s", noteTag, sty.Tool.NoteMessage.Render(noteMsg))
		formatted = formatted + "\n\n" + note
	}

	return sty.Tool.Body.Render(formatted)
}

// roundedTree styles a tool tree so multiline children stay aligned: the
// enumerator draws each branch and the indenter continues it down the child's
// wrapped lines. They share one width because the continuation bar only lines
// up with the branch when their geometry matches.
func roundedTree(t *tree.Tree, width int) *tree.Tree {
	return t.
		Enumerator(roundedEnumerator(2, width)).
		Indenter(roundedIndenter(2, width))
}

// roundedEnumerator creates a tree enumerator with rounded corners.
func roundedEnumerator(lPadding, width int) tree.Enumerator {
	lPadding, width = enumeratorDims(lPadding, width)
	return func(children tree.Children, index int) string {
		line := strings.Repeat("─", width)
		padding := strings.Repeat(" ", lPadding)
		if children.Length()-1 == index {
			return padding + "╰" + line
		}
		return padding + "├" + line
	}
}

// roundedIndenter continues a branch down a child's wrapped lines, matching
// roundedEnumerator's geometry so the bar stays under the branch.
func roundedIndenter(lPadding, width int) tree.Indenter {
	lPadding, width = enumeratorDims(lPadding, width)
	return func(children tree.Children, index int) string {
		padding := strings.Repeat(" ", lPadding)
		if children.Length()-1 == index {
			return padding + " " + strings.Repeat(" ", width)
		}
		return padding + "│" + strings.Repeat(" ", width)
	}
}

// enumeratorDims applies the shared defaults so the enumerator and indenter
// agree on geometry.
func enumeratorDims(lPadding, width int) (int, int) {
	if width == 0 {
		width = 2
	}
	if lPadding == 0 {
		lPadding = 1
	}
	return lPadding, width
}

// toolOutputMarkdownContent renders markdown content with optional truncation.
func toolOutputMarkdownContent(sty *styles.Styles, content string, width int, opts *ToolRenderOpts) string {
	expanded := opts.ExpandedContent
	content = stringext.NormalizeSpace(content)

	// Cap width for readability.
	if width > maxTextWidth {
		width = maxTextWidth
	}

	renderer := common.QuietMarkdownRenderer(sty, width)
	mu := common.LockMarkdownRenderer(renderer)
	mu.Lock()
	rendered, err := renderer.Render(content)
	mu.Unlock()
	if err != nil {
		return toolOutputPlainContent(sty, content, width, opts)
	}

	// Glamour ends with a blank, still-painted line, sometimes only a
	// code block's margin wide; drop it so the box ends with its text.
	lines := strings.Split(rendered, "\n")
	for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	maxLines := collapsedMaxLines(len(lines))
	if expanded {
		maxLines = len(lines)
	}

	var out []string
	for i, ln := range lines {
		if i >= maxLines {
			break
		}
		out = append(out, ln)
	}

	if len(lines) > maxLines && !expanded {
		opts.noteTruncated()
		out = append(
			out, sty.Tool.ContentTruncation.
				Width(width).
				Render(fmt.Sprintf(assistantMessageTruncateFormat, len(lines)-maxLines)),
		)
	}

	return sty.Tool.Body.Render(strings.Join(out, "\n"))
}

// formatToolForCopy formats the tool call for clipboard copying.
func (t *baseToolMessageItem) formatToolForCopy() string {
	var parts []string

	toolName := prettifyToolName(t.toolCall.Name)
	parts = append(parts, fmt.Sprintf("## %s Tool Call", toolName))

	if t.toolCall.Input != "" {
		params := t.formatParametersForCopy()
		if params != "" {
			parts = append(parts, "### Parameters:")
			parts = append(parts, params)
		}
	}

	if t.result != nil && t.result.ToolCallID != "" {
		if t.result.IsError {
			parts = append(parts, "### Error:")
			parts = append(parts, t.result.Content)
		} else {
			parts = append(parts, "### Result:")
			content := t.formatResultForCopy()
			if content != "" {
				parts = append(parts, content)
			}
		}
	} else if t.status == ToolStatusCanceled {
		parts = append(parts, "### Status:")
		parts = append(parts, "Cancelled")
	} else {
		parts = append(parts, "### Status:")
		parts = append(parts, "Pending...")
	}

	return strings.Join(parts, "\n\n")
}

// formatParametersForCopy formats tool parameters for clipboard copying.
func (t *baseToolMessageItem) formatParametersForCopy() string {
	switch t.toolCall.Name {
	case tools.BashToolName:
		var params tools.BashParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			cmd := strings.ReplaceAll(params.Command, "\n", " ")
			cmd = strings.ReplaceAll(cmd, "\t", "    ")
			return fmt.Sprintf("**Command:** %s", cmd)
		}
	case tools.ViewToolName:
		var params tools.ViewParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath)))
			if params.Limit > 0 {
				parts = append(parts, fmt.Sprintf("**Limit:** %d", params.Limit))
			}
			if params.Offset > 0 {
				parts = append(parts, fmt.Sprintf("**Offset:** %d", params.Offset))
			}
			return strings.Join(parts, "\n")
		}
	case tools.EditToolName:
		var params tools.EditParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath))
		}
	case tools.MultiEditToolName:
		var params tools.MultiEditParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath)))
			parts = append(parts, fmt.Sprintf("**Edits:** %d", len(params.Edits)))
			return strings.Join(parts, "\n")
		}
	case tools.WriteToolName:
		var params tools.WriteParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**File:** %s", fsext.PrettyPath(params.FilePath))
		}
	case tools.FetchToolName:
		var params tools.FetchParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**URL:** %s", params.URL))
			if params.Format != "" {
				parts = append(parts, fmt.Sprintf("**Format:** %s", params.Format))
			}
			if params.Timeout > 0 {
				parts = append(parts, fmt.Sprintf("**Timeout:** %ds", params.Timeout))
			}
			return strings.Join(parts, "\n")
		}
	case tools.WebFetchToolName:
		var params tools.WebFetchParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			return fmt.Sprintf("**URL:** %s", params.URL)
		}
	case tools.GrepToolName:
		var params tools.GrepParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Pattern:** %s", params.Pattern))
			if params.Path != "" {
				parts = append(parts, fmt.Sprintf("**Path:** %s", params.Path))
			}
			if params.Include != "" {
				parts = append(parts, fmt.Sprintf("**Include:** %s", params.Include))
			}
			if params.LiteralText {
				parts = append(parts, "**Literal:** true")
			}
			return strings.Join(parts, "\n")
		}
	case tools.GlobToolName:
		var params tools.GlobParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Pattern:** %s", params.Pattern))
			if params.Path != "" {
				parts = append(parts, fmt.Sprintf("**Path:** %s", params.Path))
			}
			return strings.Join(parts, "\n")
		}
	case tools.LSToolName:
		var params tools.LSParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			path := params.Path
			if path == "" {
				path = "."
			}
			return fmt.Sprintf("**Path:** %s", fsext.PrettyPath(path))
		}
	case tools.DownloadToolName:
		var params tools.DownloadParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**URL:** %s", params.URL))
			parts = append(parts, fmt.Sprintf("**File Path:** %s", fsext.PrettyPath(params.FilePath)))
			if params.Timeout > 0 {
				parts = append(parts, fmt.Sprintf("**Timeout:** %s", (time.Duration(params.Timeout)*time.Second).String()))
			}
			return strings.Join(parts, "\n")
		}
	case tools.SourcegraphToolName:
		var params tools.SourcegraphParams
		if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
			var parts []string
			parts = append(parts, fmt.Sprintf("**Query:** %s", params.Query))
			if params.Count > 0 {
				parts = append(parts, fmt.Sprintf("**Count:** %d", params.Count))
			}
			if params.ContextWindow > 0 {
				parts = append(parts, fmt.Sprintf("**Context:** %d", params.ContextWindow))
			}
			return strings.Join(parts, "\n")
		}
	}

	var params map[string]any
	if json.Unmarshal([]byte(t.toolCall.Input), &params) == nil {
		var parts []string
		for key, value := range params {
			displayKey := strings.ReplaceAll(key, "_", " ")
			if len(displayKey) > 0 {
				displayKey = strings.ToUpper(displayKey[:1]) + displayKey[1:]
			}
			parts = append(parts, fmt.Sprintf("**%s:** %v", displayKey, value))
		}
		return strings.Join(parts, "\n")
	}

	return ""
}

// formatResultForCopy formats tool results for clipboard copying.
func (t *baseToolMessageItem) formatResultForCopy() string {
	if t.result == nil {
		return ""
	}

	if t.result.Data != "" {
		if strings.HasPrefix(t.result.MIMEType, "image/") {
			return fmt.Sprintf("[Image: %s]", t.result.MIMEType)
		}
		return fmt.Sprintf("[Media: %s]", t.result.MIMEType)
	}

	switch t.toolCall.Name {
	case tools.BashToolName:
		return t.formatBashResultForCopy()
	case tools.ViewToolName:
		return t.formatViewResultForCopy()
	case tools.EditToolName:
		return t.formatEditResultForCopy()
	case tools.MultiEditToolName:
		return t.formatMultiEditResultForCopy()
	case tools.WriteToolName:
		return t.formatWriteResultForCopy()
	case tools.FetchToolName:
		return t.formatFetchResultForCopy()
	case tools.WebFetchToolName:
		return t.formatWebFetchResultForCopy()
	case tools.DownloadToolName, tools.GrepToolName, tools.GlobToolName, tools.LSToolName, tools.SourcegraphToolName, tools.TodosToolName:
		return fmt.Sprintf("```\n%s\n```", t.result.Content)
	default:
		return t.result.Content
	}
}

// formatBashResultForCopy formats bash tool results for clipboard.
func (t *baseToolMessageItem) formatBashResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var meta tools.BashResponseMetadata
	if t.result.Metadata != "" {
		json.Unmarshal([]byte(t.result.Metadata), &meta)
	}

	output := meta.Output
	if output == "" && t.result.Content != tools.BashNoOutput {
		output = t.result.Content
	}

	if output == "" {
		return ""
	}

	return fmt.Sprintf("```bash\n%s\n```", output)
}

// formatViewResultForCopy formats view tool results for clipboard.
func (t *baseToolMessageItem) formatViewResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var meta tools.ViewResponseMetadata
	if t.result.Metadata != "" {
		json.Unmarshal([]byte(t.result.Metadata), &meta)
	}

	if meta.Content == "" {
		return t.result.Content
	}

	lang := ""
	if meta.FilePath != "" {
		ext := strings.ToLower(filepath.Ext(meta.FilePath))
		switch ext {
		case ".go":
			lang = "go"
		case ".js", ".mjs":
			lang = "javascript"
		case ".ts":
			lang = "typescript"
		case ".py":
			lang = "python"
		case ".rs":
			lang = "rust"
		case ".java":
			lang = "java"
		case ".c":
			lang = "c"
		case ".cpp", ".cc", ".cxx":
			lang = "cpp"
		case ".sh", ".bash":
			lang = "bash"
		case ".json":
			lang = "json"
		case ".yaml", ".yml":
			lang = "yaml"
		case ".xml":
			lang = "xml"
		case ".html":
			lang = "html"
		case ".css":
			lang = "css"
		case ".md":
			lang = "markdown"
		}
	}

	var result strings.Builder
	if lang != "" {
		fmt.Fprintf(&result, "```%s\n", lang)
	} else {
		result.WriteString("```\n")
	}
	result.WriteString(meta.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatEditResultForCopy formats edit tool results for clipboard.
func (t *baseToolMessageItem) formatEditResultForCopy() string {
	if t.result == nil || t.result.Metadata == "" {
		if t.result != nil {
			return t.result.Content
		}
		return ""
	}

	var meta tools.EditResponseMetadata
	if json.Unmarshal([]byte(t.result.Metadata), &meta) != nil {
		return t.result.Content
	}

	var params tools.EditParams
	json.Unmarshal([]byte(t.toolCall.Input), &params)

	var result strings.Builder

	if meta.OldContent != "" || meta.NewContent != "" {
		fileName := params.FilePath
		if fileName != "" {
			fileName = fsext.PrettyPath(fileName)
		}
		diffContent, additions, removals := diff.GenerateDiff(meta.OldContent, meta.NewContent, fileName)

		fmt.Fprintf(&result, "Changes: +%d -%d\n", additions, removals)
		result.WriteString("```diff\n")
		result.WriteString(diffContent)
		result.WriteString("\n```")
	}

	return result.String()
}

// formatMultiEditResultForCopy formats multi-edit tool results for clipboard.
func (t *baseToolMessageItem) formatMultiEditResultForCopy() string {
	if t.result == nil || t.result.Metadata == "" {
		if t.result != nil {
			return t.result.Content
		}
		return ""
	}

	var meta tools.MultiEditResponseMetadata
	if json.Unmarshal([]byte(t.result.Metadata), &meta) != nil {
		return t.result.Content
	}

	var params tools.MultiEditParams
	json.Unmarshal([]byte(t.toolCall.Input), &params)

	var result strings.Builder
	if meta.OldContent != "" || meta.NewContent != "" {
		fileName := params.FilePath
		if fileName != "" {
			fileName = fsext.PrettyPath(fileName)
		}
		diffContent, additions, removals := diff.GenerateDiff(meta.OldContent, meta.NewContent, fileName)

		fmt.Fprintf(&result, "Changes: +%d -%d\n", additions, removals)
		result.WriteString("```diff\n")
		result.WriteString(diffContent)
		result.WriteString("\n```")
	}

	return result.String()
}

// formatWriteResultForCopy formats write tool results for clipboard.
func (t *baseToolMessageItem) formatWriteResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.WriteParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	lang := ""
	if params.FilePath != "" {
		ext := strings.ToLower(filepath.Ext(params.FilePath))
		switch ext {
		case ".go":
			lang = "go"
		case ".js", ".mjs":
			lang = "javascript"
		case ".ts":
			lang = "typescript"
		case ".py":
			lang = "python"
		case ".rs":
			lang = "rust"
		case ".java":
			lang = "java"
		case ".c":
			lang = "c"
		case ".cpp", ".cc", ".cxx":
			lang = "cpp"
		case ".sh", ".bash":
			lang = "bash"
		case ".json":
			lang = "json"
		case ".yaml", ".yml":
			lang = "yaml"
		case ".xml":
			lang = "xml"
		case ".html":
			lang = "html"
		case ".css":
			lang = "css"
		case ".md":
			lang = "markdown"
		}
	}

	var result strings.Builder
	fmt.Fprintf(&result, "File: %s\n", fsext.PrettyPath(params.FilePath))
	if lang != "" {
		fmt.Fprintf(&result, "```%s\n", lang)
	} else {
		result.WriteString("```\n")
	}
	result.WriteString(params.Content)
	result.WriteString("\n```")

	return result.String()
}

// formatFetchResultForCopy formats fetch tool results for clipboard.
func (t *baseToolMessageItem) formatFetchResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.FetchParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	var result strings.Builder
	if params.URL != "" {
		fmt.Fprintf(&result, "URL: %s\n", params.URL)
	}
	if params.Format != "" {
		fmt.Fprintf(&result, "Format: %s\n", params.Format)
	}
	if params.Timeout > 0 {
		fmt.Fprintf(&result, "Timeout: %ds\n", params.Timeout)
	}
	result.WriteString("\n")

	result.WriteString(t.result.Content)

	return result.String()
}

// formatWebFetchResultForCopy formats web fetch tool results for clipboard.
func (t *baseToolMessageItem) formatWebFetchResultForCopy() string {
	if t.result == nil {
		return ""
	}

	var params tools.WebFetchParams
	if json.Unmarshal([]byte(t.toolCall.Input), &params) != nil {
		return t.result.Content
	}

	var result strings.Builder
	fmt.Fprintf(&result, "URL: %s\n\n", params.URL)
	result.WriteString("```markdown\n")
	result.WriteString(t.result.Content)
	result.WriteString("\n```")

	return result.String()
}

// prettifyToolName returns a human-readable name for tool names.
func prettifyToolName(name string) string {
	switch name {
	case tools.BashToolName:
		return "Bash"
	case tools.JobOutputToolName:
		return "Job: Output"
	case tools.JobKillToolName:
		return "Job: Kill"
	case tools.DownloadToolName:
		return "Download"
	case tools.EditToolName:
		return "Edit"
	case tools.MultiEditToolName:
		return "Multi-Edit"
	case tools.FetchToolName:
		return "Fetch"
	case tools.WebFetchToolName:
		return "Fetch"
	case tools.WebSearchToolName:
		return "Search"
	case tools.GlobToolName:
		return "Glob"
	case tools.GrepToolName:
		return "Grep"
	case tools.LSToolName:
		return "List"
	case tools.SourcegraphToolName:
		return "Sourcegraph"
	case tools.TodosToolName:
		return "To-Do"
	case tools.ViewToolName:
		return "View"
	case tools.WriteToolName:
		return "Write"
	default:
		return humanizedToolName(name)
	}
}
