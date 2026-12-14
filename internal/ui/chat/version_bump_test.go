package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/crush/internal/ui/list"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// versionedItem is the cross-cutting interface every chat item type
// must satisfy under F6: every documented mutator must bump the
// shared version counter so the list-level memo invalidates.
type versionedItem interface {
	list.Item
	Version() uint64
}

// requireBump asserts that the supplied mutator advances the item's
// Version(). The mutator runs once; an absent bump is a regression
// (the list cache would keep serving stale output).
func requireBump(t *testing.T, name string, item versionedItem, mutate func()) {
	t.Helper()
	before := item.Version()
	mutate()
	after := item.Version()
	require.Greaterf(t, after, before, "%s must bump Version() (before=%d, after=%d)", name, before, after)
}

// TestAssistantMessageItem_MutatorsBumpVersion enumerates every
// documented mutator on AssistantMessageItem and asserts each one
// advances Version().
func TestAssistantMessageItem_MutatorsBumpVersion(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	build := func(thinking, content string) *message.Message {
		parts := []message.ContentPart{
			message.ReasoningContent{
				Thinking:   thinking,
				StartedAt:  testStartedAt,
				FinishedAt: testFinishedAt,
			},
		}
		if content != "" {
			parts = append(parts, message.TextContent{Text: content})
		}
		return &message.Message{ID: "a-mut", Role: message.Assistant, Parts: parts}
	}

	// Long enough that the collapsed thinking view hides lines, so
	// ToggleExpanded has a real state transition to bump.
	longThinking := strings.Repeat("thought\n", maxCollapsedThinkingHeight+4)
	item := NewAssistantMessageItem(&sty, build(longThinking, "content")).(*AssistantMessageItem)

	requireBump(t, "SetMessage", item, func() {
		item.SetMessage(build(longThinking, "more content"))
	})
	requireBump(t, "SetFocused", item, func() {
		item.SetFocused(true)
	})
	requireBump(t, "SetHighlight", item, func() {
		item.SetHighlight(0, 0, 0, 5)
	})
	// ToggleExpanded only mutates state when the thinking view
	// actually hides content — which the long fixture provides.
	requireBump(t, "ToggleExpanded", item, func() {
		item.ToggleExpanded()
	})
}

// TestUserMessageItem_MutatorsBumpVersion enumerates UserMessageItem
// mutators.
func TestUserMessageItem_MutatorsBumpVersion(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	r := attachments.NewRenderer(sty.Attachments)
	msg := &message.Message{
		ID:   "u-mut",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "Hello"},
		},
	}
	item := NewUserMessageItem(&sty, msg, r).(*UserMessageItem)

	requireBump(t, "SetFocused", item, func() {
		item.SetFocused(true)
	})
	requireBump(t, "SetHighlight", item, func() {
		item.SetHighlight(0, 0, 0, 3)
	})
}

// TestAssistantInfoItem_Versioned sanity-checks the AssistantInfoItem
// wiring. The item carries only immutable data after construction; we
// still assert Version() is callable.
func TestAssistantInfoItem_Versioned(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	cfg := &config.Config{}
	msg := &message.Message{
		ID:    "info",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn, Time: time.Now().Unix()}},
	}
	item := NewAssistantInfoItem(&sty, msg, cfg, time.Unix(0, 0)).(*AssistantInfoItem)

	// Version() is callable and starts at zero.
	require.Equal(t, uint64(0), item.Version())
}

// TestBaseToolMessageItem_MutatorsBumpVersion enumerates the base
// tool item mutators. Specific tool types layer on top of this
// base; the base bumps cover the shared mutator surface.
func TestBaseToolMessageItem_MutatorsBumpVersion(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	tc := message.ToolCall{ID: "tc1", Name: "bash", Input: "{}", Finished: false}
	item := NewToolMessageItem(&sty, "msg", tc, nil, false, "")

	v := item.(versionedItem)

	requireBump(t, "SetFocused", v, func() {
		if f, ok := item.(list.Focusable); ok {
			f.SetFocused(true)
		}
	})
	requireBump(t, "SetHighlight", v, func() {
		if h, ok := item.(list.Highlightable); ok {
			h.SetHighlight(0, 0, 0, 3)
		}
	})
	requireBump(t, "SetToolCall", v, func() {
		tc2 := tc
		tc2.Input = `{"command":"echo"}`
		tc2.Finished = true
		item.SetToolCall(tc2)
	})
	requireBump(t, "SetResult", v, func() {
		item.SetResult(&message.ToolResult{ToolCallID: "tc1", Content: strings.Repeat("ok\n", 20)})
	})
	// The card reports truncation only after a render, so populate it
	// before exercising the toggle.
	_ = item.Render(80)
	requireBump(t, "SetStatus", v, func() {
		item.SetStatus(ToolStatusSuccess)
	})
	requireBump(t, "ToggleExpanded", v, func() {
		if e, ok := item.(Expandable); ok {
			e.ToggleExpanded()
		}
	})
	requireBump(t, "SetCompact", v, func() {
		if c, ok := item.(Compactable); ok {
			c.SetCompact(true)
		}
	})
}

// TestAssistantMessageItem_AdvanceBumpsVersion covers the spinner
// regression: while the assistant message is spinning, every clock
// frame fed through Advance must bump Version() so the list-level
// cache invalidates and the next draw re-renders the advanced spinner
// frame. Without this bump the cached entry's version stays put and
// the spinner appears frozen.
func TestAssistantMessageItem_AdvanceBumpsVersion(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	streaming := &message.Message{
		ID:   "spin",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ReasoningContent{Thinking: "thinking..."},
		},
	}
	item := NewAssistantMessageItem(&sty, streaming).(*AssistantMessageItem)
	require.True(t, item.Spinning())

	requireBump(t, "Advance", item, func() {
		item.Advance()
	})

	// A non-spinning item must not bump on Advance: the bump only
	// makes sense while the spinner is live, and a stray bump on a
	// finished item would needlessly invalidate its cache entry.
	finished := &message.Message{
		ID:   "spin",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "done"},
			message.Finish{Reason: message.FinishReasonEndTurn, Time: testFinishTime},
		},
	}
	item.SetMessage(finished)
	require.False(t, item.Spinning())
	before := item.Version()
	item.Advance()
	require.Equal(t, before, item.Version(), "Advance must not bump Version() on a non-spinning item")
}

func requireNoBump(t *testing.T, name string, item versionedItem, mutate func()) {
	t.Helper()
	before := item.Version()
	mutate()
	after := item.Version()
	require.Equalf(t, before, after,
		"%s must not bump Version() (before=%d, after=%d)", name, before, after)
}

// TestBaseToolMessageItem_AdvanceBumpsVersion is the spinner
// regression test for non-agent tools: while the tool is spinning,
// every clock frame must bump Version() so the list-level cache
// invalidates and the next draw re-renders the advanced spinner
// frame. A finished tool must not bump and must report that it no
// longer needs frames.
func TestBaseToolMessageItem_AdvanceBumpsVersion(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	tc := message.ToolCall{ID: "tc-spin", Name: "bash", Input: "{}", Finished: false}
	item := NewToolMessageItem(&sty, "msg", tc, nil, false, "")
	v := item.(versionedItem)
	a, ok := item.(Animatable)
	require.True(t, ok, "base tool message item must implement Animatable")
	require.True(t, a.Spinning())

	requireBump(t, "Advance[spinning]", v, func() {
		a.Advance()
	})

	// Finished → no bump. A stray bump would needlessly invalidate the
	// cache entry.
	tcFinished := tc
	tcFinished.Finished = true
	item.SetToolCall(tcFinished)
	item.SetResult(&message.ToolResult{ToolCallID: tc.ID, Content: "ok"})
	require.False(t, a.Spinning(), "finished tool must not request frames")

	requireNoBump(t, "Advance[finished]", v, func() {
		a.Advance()
	})
}
