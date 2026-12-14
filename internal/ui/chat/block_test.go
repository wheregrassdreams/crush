package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/stretchr/testify/require"
)

// blockTestStyles returns a style set for block action tests.
func blockTestStyles() *styles.Styles {
	sty := styles.CharmtonePantera()
	return &sty
}

// blockTestUser builds a user message item carrying text.
func blockTestUser(sty *styles.Styles, text string) *UserMessageItem {
	return NewUserMessageItem(sty, &message.Message{
		ID:    "user-1",
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	}, nil).(*UserMessageItem)
}

// blockTestAssistant builds an assistant message item with optional thinking.
func blockTestAssistant(sty *styles.Styles, text, thinking string) *AssistantMessageItem {
	parts := []message.ContentPart{message.TextContent{Text: text}}
	if thinking != "" {
		parts = append(parts, message.ReasoningContent{Thinking: thinking})
	}
	return NewAssistantMessageItem(sty, &message.Message{
		ID:    "assistant-1",
		Role:  message.Assistant,
		Parts: parts,
	}).(*AssistantMessageItem)
}

func TestBlockText(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()

	t.Run("user message", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestUser(sty, "hello from the user"))
		require.True(t, ok)
		require.Equal(t, "hello from the user", text)
	})

	t.Run("assistant content", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestAssistant(sty, "assistant reply", "private reasoning"))
		require.True(t, ok)
		require.Equal(t, "assistant reply", text, "the visible response wins over thinking")
	})

	t.Run("assistant thinking only", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(blockTestAssistant(sty, "", "only reasoning"))
		require.True(t, ok)
		require.Equal(t, "only reasoning", text)
	})

	t.Run("tool card", func(t *testing.T) {
		t.Parallel()
		item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
			ID:       "tool-1",
			Name:     "view",
			Input:    `{"file_path":"main.go"}`,
			Finished: true,
		}, &message.ToolResult{
			ToolCallID: "tool-1",
			Name:       "view",
			Content:    "package main",
		}, false, "/tmp")
		text, ok := BlockText(item)
		require.True(t, ok)
		require.Contains(t, text, "View Tool Call")
		require.Contains(t, text, "package main")
	})

	t.Run("shell item", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(NewShellItem(sty, "echo hi", "hi\n", 0))
		require.True(t, ok)
		require.Equal(t, "$ echo hi\nhi", text)
	})

	t.Run("notice item", func(t *testing.T) {
		t.Parallel()
		text, ok := BlockText(NewNoticeItem(sty, "local note"))
		require.True(t, ok)
		require.Equal(t, "local note", text)
	})

	t.Run("assistant info has no text", func(t *testing.T) {
		t.Parallel()
		item := NewAssistantInfoItem(sty, &message.Message{ID: "m-1"}, &config.Config{}, time.Now())
		_, ok := BlockText(item)
		require.False(t, ok)
	})

	t.Run("image-only user message has no text", func(t *testing.T) {
		t.Parallel()
		item := NewUserMessageItem(sty, &message.Message{
			ID:   "user-image",
			Role: message.User,
			Parts: []message.ContentPart{message.BinaryContent{
				Path:     "cat.png",
				MIMEType: "image/png",
				Data:     []byte("not-an-image"),
			}},
		}, nil)
		_, ok := BlockText(item)
		require.False(t, ok)
	})

	t.Run("pending assistant has no text", func(t *testing.T) {
		t.Parallel()
		item := NewPendingAssistantItem(sty, "session-1")
		_, ok := BlockText(item)
		require.False(t, ok)
	})
}

func TestBlockExpandable(t *testing.T) {
	t.Parallel()

	sty := blockTestStyles()

	t.Run("plain user message is not expandable", func(t *testing.T) {
		t.Parallel()
		expandable, expanded := BlockExpandable(blockTestUser(sty, "hello"))
		require.False(t, expandable)
		require.False(t, expanded)
	})

	t.Run("short tool card is not expandable", func(t *testing.T) {
		t.Parallel()
		item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
			ID:       "tool-1",
			Name:     "view",
			Input:    `{"file_path":"main.go"}`,
			Finished: true,
		}, &message.ToolResult{ToolCallID: "tool-1", Name: "view", Content: "package main"}, false, "/tmp")
		_ = item.Render(80)
		expandable, expanded := BlockExpandable(item)
		require.False(t, expandable, "output that already fits has nothing to expand")
		require.False(t, expanded)
		require.False(t, item.(Expandable).ToggleExpanded(),
			"toggling a short card is a no-op")
	})

	t.Run("truncated tool card reports its toggle state", func(t *testing.T) {
		t.Parallel()
		item := NewToolMessageItem(sty, "msg-1", message.ToolCall{
			ID:       "tool-1",
			Name:     "view",
			Input:    `{"file_path":"main.go"}`,
			Finished: true,
		}, &message.ToolResult{ToolCallID: "tool-1", Name: "view", Content: buildLines(20)}, false, "/tmp")
		_ = item.Render(80)
		expandable, expanded := BlockExpandable(item)
		require.True(t, expandable)
		require.False(t, expanded)

		require.True(t, item.(Expandable).ToggleExpanded())
		_ = item.Render(80)
		expandable, expanded = BlockExpandable(item)
		require.True(t, expandable)
		require.True(t, expanded)
	})

	t.Run("short shell item is not expandable", func(t *testing.T) {
		t.Parallel()
		item := NewShellItem(sty, "echo hi", "hi", 0)
		_ = item.Render(80)
		expandable, _ := BlockExpandable(item)
		require.False(t, expandable)
		require.False(t, item.(Expandable).ToggleExpanded(),
			"toggling a short shell item is a no-op")
	})

	t.Run("truncated shell item reports its toggle state", func(t *testing.T) {
		t.Parallel()
		item := NewShellItem(sty, "seq 1 100", buildLines(20), 0)
		_ = item.Render(80)
		expandable, expanded := BlockExpandable(item)
		require.True(t, expandable)
		require.False(t, expanded)

		require.True(t, item.(Expandable).ToggleExpanded())
		_, expanded = BlockExpandable(item)
		require.True(t, expanded)
	})

	t.Run("assistant expands only with hidden thinking", func(t *testing.T) {
		t.Parallel()
		without := blockTestAssistant(sty, "reply", "")
		expandable, _ := BlockExpandable(without)
		require.False(t, expandable, "an assistant turn without thinking has nothing to expand")

		short := blockTestAssistant(sty, "reply", "one-line thought")
		_ = short.Render(80)
		expandable, _ = BlockExpandable(short)
		require.False(t, expandable, "a short thought has nothing to expand")

		long := blockTestAssistant(sty, "reply", strings.Repeat("line\n\n", 20))
		_ = long.Render(80)
		expandable, expanded := BlockExpandable(long)
		require.True(t, expandable)
		require.False(t, expanded)
		require.True(t, long.ToggleExpanded())
		_, expanded = BlockExpandable(long)
		require.True(t, expanded)
	})
}

func TestBlockMaximizable(t *testing.T) {
	t.Parallel()

	require.False(t, BlockMaximizable(""), "empty text is not maximizable")
	require.False(t, BlockMaximizable("   \n  "), "whitespace is not maximizable")
	require.False(t, BlockMaximizable("hello world"), "a short line stays in the card")
	tenLines := strings.Repeat("line\n", 9) + "line"
	require.False(t, BlockMaximizable(tenLines), "ten lines still fit the collapsed view")
	elevenLines := strings.Repeat("line\n", 10) + "line"
	require.True(t, BlockMaximizable(elevenLines), "more than ten lines offers Maximize")
	require.True(t, BlockMaximizable(strings.Repeat("word ", 60)),
		"a long single line offers Maximize")
}
